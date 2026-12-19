//go:build multiplexer

package embedding

import _ "embed"

var (
	//go:embed celestia-app_darwin_v3_amd64.tar.gz
	v3binaryCompressed []byte

	//go:embed celestia-app_darwin_v4_amd64.tar.gz
	v4binaryCompressed []byte

	//go:embed celestia-app_darwin_v5_amd64.tar.gz
	v5binaryCompressed []byte

	//go:embed celestia-app_darwin_v6_amd64.tar.gz
	v6binaryCompressed []byte

	//go:embed celestia-app_darwin_v7_amd64.tar.gz
	v7binaryCompressed []byte

	//go:embed celestia-app_darwin_v8_amd64.tar.gz
	v8binaryCompressed []byte

	//go:embed celestia-app_darwin_v9_amd64.tar.gz
	v9binaryCompressed []byte

	//go:embed celestia-app_darwin_v10_amd64.tar.gz
	v10binaryCompressed []byte

	//go:embed celestia-app_darwin_v11_amd64.tar.gz
	v11binaryCompressed []byte

	//go:embed celestia-app_darwin_v12_amd64.tar.gz
	v12binaryCompressed []byte
)
