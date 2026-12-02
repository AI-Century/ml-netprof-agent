module github.com/AI-Century/ml-netprof-agent

go 1.23

// Note: -tags nvlink builds require Go 1.23+ (go-dcgm dependency).
// Use Go 1.23 on Linux GPU nodes for those builds.
toolchain go1.23.0

require (
	github.com/NVIDIA/go-dcgm v0.0.0-20260214140307-ad5d86fe3d32
	github.com/prometheus/client_golang v1.19.1
	github.com/prometheus/client_model v0.5.0
	github.com/prometheus/common v0.48.0
	golang.org/x/sys v0.20.0
	gopkg.in/yaml.v3 v3.0.1
)

require (
	github.com/beorn7/perks v1.0.1 // indirect
	github.com/bits-and-blooms/bitset v1.22.0 // indirect
	github.com/cespare/xxhash/v2 v2.2.0 // indirect
	github.com/davecgh/go-spew v1.1.2-0.20180830191138-d8f796af33cc // indirect
	github.com/kr/text v0.2.0 // indirect
	github.com/pmezard/go-difflib v1.0.1-0.20181226105442-5d4384ee4fb2 // indirect
	github.com/prometheus/procfs v0.12.0 // indirect
	github.com/stretchr/testify v1.10.0 // indirect
	google.golang.org/protobuf v1.33.0 // indirect
)
