module github.com/kelindar/enclave/cmd/bench

go 1.26.0

require (
	github.com/kelindar/bench v0.4.3
	github.com/kelindar/enclave v0.4.0
	github.com/kelindar/enclave/driver/cloudflare v0.2.0
	github.com/stretchr/testify v1.12.1
)

require (
	github.com/coder/acp-go-sdk v0.20.0 // indirect
	github.com/ebitengine/purego v0.10.2 // indirect
	github.com/go-ole/go-ole v1.2.6 // indirect
	github.com/gorilla/websocket v1.5.3 // indirect
	github.com/lufia/plan9stats v0.0.0-20211012122336-39d0f177ccd0 // indirect
	github.com/power-devops/perfstat v0.0.0-20240221224432-82ca36839d55 // indirect
	github.com/shirou/gopsutil/v4 v4.26.8 // indirect
	github.com/tklauser/go-sysconf v0.3.16 // indirect
	github.com/tklauser/numcpus v0.11.0 // indirect
	github.com/yusufpapurcu/wmi v1.2.4 // indirect
	go.yaml.in/yaml/v3 v3.0.5 // indirect
	golang.org/x/sys v0.49.0 // indirect
	gonum.org/v1/gonum v0.17.0 // indirect
)

replace github.com/kelindar/enclave => ../..

replace github.com/kelindar/enclave/driver/cloudflare => ../../driver/cloudflare
