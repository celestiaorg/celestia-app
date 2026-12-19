//go:build multiplexer

package embedding

import _ "embed"

var (
	//go:embed celestia-app_darwin_v3_arm64.tar.gz
	v3binaryCompressed []byte

	//go:embed celestia-app_darwin_v4_arm64.tar.gz
	v4binaryCompressed []byte

	//go:embed celestia-app_darwin_v5_arm64.tar.gz
	v5binaryCompressed []byte

	//go:embed celestia-app_darwin_v6_arm64.tar.gz
	v6binaryCompressed []byte

	//go:embed celestia-app_darwin_v7_arm64.tar.gz
	v7binaryCompressed []byte

	//go:embed celestia-app_darwin_v8_arm64.tar.gz
	v8binaryCompressed []byte

	//go:embed celestia-app_darwin_v9_arm64.tar.gz
	v9binaryCompressed []byte

	//go:embed celestia-app_darwin_v10_arm64.tar.gz
	v10binaryCompressed []byte

	//go:embed celestia-app_darwin_v11_arm64.tar.gz
	v11binaryCompressed []byte

	//go:embed celestia-app_darwin_v12_arm64.tar.gz
	v12binaryCompressed []byte
)
