module github.com/q15co/q15/systems/proxy

go 1.27.4

require (
	github.com/elazarl/goproxy v1.8.2
	github.com/q15co/q15/libs/decision v0.0.0
	github.com/q15co/q15/libs/proxy-contract v0.0.0
	golang.org/x/image v0.47.0
	google.golang.org/grpc v1.83.2
)

require (
	github.com/stretchr/testify v1.12.1 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	golang.org/x/net v0.62.0 // indirect
	golang.org/x/sys v0.49.0 // indirect
	golang.org/x/text v0.43.0 // indirect
	google.golang.org/genproto/googleapis/rpc v0.0.0-20260526163538-3dc84a4a5aaa // indirect
	google.golang.org/protobuf v1.36.11 // indirect
)

replace github.com/q15co/q15/libs/proxy-contract => ../../libs/proxy-contract

replace github.com/q15co/q15/libs/decision => ../../libs/decision
