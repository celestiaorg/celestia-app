package app

import (
	"context"
	"fmt"
	"strings"

	"cosmossdk.io/errors"
	"github.com/celestiaorg/celestia-app/v12/pkg/txutil"
	blobtypes "github.com/celestiaorg/celestia-app/v12/x/blob/types"
	squaretx "github.com/celestiaorg/go-square/v4/tx"
	codectypes "github.com/cosmos/cosmos-sdk/codec/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	gogogrpc "github.com/cosmos/gogoproto/grpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// maxQueryRequestDepth is the deepest message nesting that the node decodes in
// a query request. The generated gogoproto decoders set no limit of their own.
// Honest requests nest far less: Any values unpack at most 10 levels deep.
const maxQueryRequestDepth = 100

var errQueryTooDeep = errors.Wrapf(sdkerrors.ErrInvalidRequest, "query request is nested too deeply: the limit is %d message levels", maxQueryRequestDepth)

var errQueryGroup = errors.Wrap(sdkerrors.ErrInvalidRequest, "query request contains a protobuf group")

// txDecodeBytes is the field that holds an encoded tx, which can be wrapped in
// a BlobTx or IndexWrapper.
const txDecodeBytes protoreflect.FullName = "cosmos.tx.v1beta1.TxDecodeRequest.tx_bytes"

const anyFullName protoreflect.FullName = "google.protobuf.Any"

// encodedMessages lists bytes fields that hold an encoded message that a query
// handler decodes and encodes again.
var encodedMessages = map[protoreflect.FullName]protoreflect.FullName{
	txDecodeBytes:                             "cosmos.tx.v1beta1.TxRaw",
	"cosmos.tx.v1beta1.TxRaw.body_bytes":      "cosmos.tx.v1beta1.TxBody",
	"cosmos.tx.v1beta1.TxRaw.auth_info_bytes": "cosmos.tx.v1beta1.AuthInfo",
}

// requestDescriptor returns the request message of the gRPC method at path,
// for example /cosmos.tx.v1beta1.Service/Simulate, or nil if path names no method.
func requestDescriptor(resolver codectypes.InterfaceRegistry, path string) protoreflect.MessageDescriptor {
	service, method, ok := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if !ok {
		return nil
	}
	return methodInput(resolver, service, method)
}

func methodInput(resolver codectypes.InterfaceRegistry, service, method string) protoreflect.MessageDescriptor {
	desc, err := resolver.FindDescriptorByName(protoreflect.FullName(service))
	if err != nil {
		return nil
	}
	sd, ok := desc.(protoreflect.ServiceDescriptor)
	if !ok {
		return nil
	}
	md := sd.Methods().ByName(protoreflect.Name(method))
	if md == nil {
		return nil
	}
	return md.Input()
}

// checkRequestDepth returns an error if the encoded message bz of type md nests
// messages more than maxQueryRequestDepth levels deep or contains a group. It
// does not look inside unknown fields, which the decoders skip without recursion.
func checkRequestDepth(resolver codectypes.InterfaceRegistry, bz []byte, md protoreflect.MessageDescriptor) error {
	return checkDepth(resolver, bz, md, 1)
}

func checkDepth(resolver codectypes.InterfaceRegistry, bz []byte, md protoreflect.MessageDescriptor, depth int) error {
	if depth > maxQueryRequestDepth {
		return errQueryTooDeep
	}
	isAny := md.FullName() == anyFullName
	var typeURL, anyValue []byte
	for len(bz) > 0 {
		num, typ, value, n, err := consumeField(bz)
		if err != nil {
			return err
		}
		bz = bz[n:]
		fd := md.Fields().ByNumber(num)
		if typ != protowire.BytesType || fd == nil {
			continue
		}
		if isAny {
			// As in the decoders, the last occurrence of a field wins.
			switch fd.Name() {
			case "type_url":
				typeURL = value
			case "value":
				anyValue = value
			}
			continue
		}
		child := embeddedMessage(resolver, fd)
		if child == nil {
			continue
		}
		if fd.FullName() == txDecodeBytes {
			value = unwrapTx(value)
		}
		if err := checkDepth(resolver, value, child, depth+1); err != nil {
			return err
		}
	}
	return checkAnyDepth(resolver, string(typeURL), anyValue, depth)
}

// checkAnyDepth checks the message that an Any at the given depth holds.
func checkAnyDepth(resolver codectypes.InterfaceRegistry, typeURL string, value []byte, depth int) error {
	if typeURL == "" {
		return nil
	}
	// A type that does not resolve cannot be unpacked, so it is not decoded.
	// Resolve first: it is the cheaper lookup for an unknown name.
	if _, err := resolver.Resolve(typeURL); err != nil {
		return nil
	}
	name := typeURL[strings.LastIndexByte(typeURL, '/')+1:]
	desc, err := resolver.FindDescriptorByName(protoreflect.FullName(name))
	if err != nil {
		return nil
	}
	child, ok := desc.(protoreflect.MessageDescriptor)
	if !ok {
		return nil
	}
	return checkDepth(resolver, value, child, depth+1)
}

// consumeField reads the first field of bz and returns its size n. It returns
// the value of a length-delimited field only.
func consumeField(bz []byte) (num protowire.Number, typ protowire.Type, value []byte, n int, err error) {
	num, typ, n = protowire.ConsumeTag(bz)
	if n < 0 {
		return num, typ, nil, 0, malformedRequest(n)
	}
	var m int
	switch typ {
	case protowire.StartGroupType, protowire.EndGroupType:
		// No message uses groups, and protowire skips them recursively.
		return num, typ, nil, 0, errQueryGroup
	case protowire.BytesType:
		value, m = protowire.ConsumeBytes(bz[n:])
	default:
		m = protowire.ConsumeFieldValue(num, typ, bz[n:])
	}
	if m < 0 {
		return num, typ, nil, 0, malformedRequest(m)
	}
	return num, typ, value, n + m, nil
}

// unwrapTx returns the encoded TxRaw that the tx decoder (see
// encoding.MakeConfig) reads from txBytes, or nil if it rejects the envelope.
func unwrapTx(txBytes []byte) []byte {
	if _, plain := txutil.PlainSDKBody(txBytes); plain {
		return txBytes
	}
	blobTx, isBlobTx, err := squaretx.UnmarshalBlobTxNoCopy(txBytes)
	if isBlobTx {
		if err != nil {
			return nil
		}
		txBytes = blobTx.Tx
	}
	if wrapper, ok := blobtypes.UnmarshalIndexWrapper(txBytes); ok {
		return wrapper.Tx
	}
	return txBytes
}

// embeddedMessage returns the message type that a length-delimited value of fd
// holds, or nil if it holds no message.
func embeddedMessage(resolver codectypes.InterfaceRegistry, fd protoreflect.FieldDescriptor) protoreflect.MessageDescriptor {
	switch fd.Kind() {
	case protoreflect.MessageKind:
		return fd.Message()
	case protoreflect.BytesKind:
	default:
		return nil
	}
	name, ok := encodedMessages[fd.FullName()]
	if !ok {
		return nil
	}
	desc, err := resolver.FindDescriptorByName(name)
	if err != nil {
		return nil
	}
	md, _ := desc.(protoreflect.MessageDescriptor)
	return md
}

func malformedRequest(n int) error {
	return errors.Wrapf(sdkerrors.ErrInvalidRequest, "malformed query request: %v", protowire.ParseError(n))
}

// rawRequest captures the encoded bytes of a gRPC request. gRPC frees its
// request buffer after the first decode, but the server's codec is a
// []byte codec, so grpc-go passes Unmarshal a fresh copy that stays valid.
type rawRequest []byte

func (r *rawRequest) Reset()                    { *r = nil }
func (r *rawRequest) String() string            { return fmt.Sprintf("%d request bytes", len(*r)) }
func (*rawRequest) ProtoMessage()               {}
func (r *rawRequest) Unmarshal(bz []byte) error { *r = bz; return nil }

// depthCheckingServer registers gRPC services whose method handlers check the
// nesting depth of each request before it is decoded.
type depthCheckingServer struct {
	gogogrpc.Server
	resolver codectypes.InterfaceRegistry
	// codec decodes requests once their depth is checked. It must decode as
	// the server's codec does.
	codec encoding.Codec
}

func (s depthCheckingServer) RegisterService(sd *grpc.ServiceDesc, ss any) {
	desc := *sd
	desc.Methods = make([]grpc.MethodDesc, len(sd.Methods))
	for i, method := range sd.Methods {
		input := methodInput(s.resolver, sd.ServiceName, method.MethodName)
		if input == nil {
			// The query router already requires a descriptor for every method.
			panic(fmt.Sprintf("no request descriptor for gRPC method /%s/%s", sd.ServiceName, method.MethodName))
		}
		next := method.Handler
		desc.Methods[i] = grpc.MethodDesc{
			MethodName: method.MethodName,
			Handler: func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
				// gRPC frees the request after dec returns, so call it only once.
				var raw rawRequest
				if err := dec(&raw); err != nil {
					return nil, err
				}
				if err := checkRequestDepth(s.resolver, raw, input); err != nil {
					return nil, status.Error(codes.InvalidArgument, err.Error())
				}
				decodeRaw := func(v any) error {
					if err := s.codec.Unmarshal(raw, v); err != nil {
						return status.Errorf(codes.Internal, "grpc: error unmarshalling request: %v", err)
					}
					return nil
				}
				return next(srv, ctx, decodeRaw, interceptor)
			},
		}
	}
	s.Server.RegisterService(&desc, ss)
}
