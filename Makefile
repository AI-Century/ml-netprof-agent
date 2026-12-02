.PHONY: build-darwin build-linux build-linux-ib build-linux-nvidia build-linux-full build-linux-amd64 build-linux-ib-amd64 build-linux-nvidia-amd64 build-linux-full-amd64 build-linux-arm64 build-linux-ib-arm64 build-linux-nvidia-arm64 build-linux-full-arm64 rust-amd64 rust-arm64 smoke test test-linux-ib test-nvlink vet-linux-ib vet-linux-nvidia

# Release builds drop the symbol table and DWARF (-s -w) and local paths
# (-trimpath): about a third smaller, same code; panics still print stack
# traces. Override with GO_BUILD_FLAGS= for a debug build. Added in the
# AI-Century fork (O11).
GO_BUILD_FLAGS ?= -trimpath -ldflags="-s -w"

# Build native macOS binary (for local dev/testing on macOS)
build-darwin:
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build $(GO_BUILD_FLAGS) -o bin/agent-darwin ./cmd/agent

# Linux: Ethernet only (CGO_ENABLED=0 — no DCGM)
build-linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GO_BUILD_FLAGS) -o bin/agent-linux ./cmd/agent

# Linux: Ethernet + InfiniBand sysfs collector
build-linux-ib:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GO_BUILD_FLAGS) -tags infiniband -o bin/agent-linux-ib ./cmd/agent

# Linux arm64 (Jetson, Pi, Grace): Ethernet only, static, no cgo. Added in the AI-Century fork.
build-linux-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build $(GO_BUILD_FLAGS) -o bin/agent-linux-arm64 ./cmd/agent

# Linux arm64: Ethernet + InfiniBand sysfs collector, no cgo. Added in the AI-Century fork.
build-linux-ib-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build $(GO_BUILD_FLAGS) -tags infiniband -o bin/agent-linux-ib-arm64 ./cmd/agent

# Linux arm64: Ethernet + NVLink/DCGM (Grace Hopper, GB200), cgo. Build it on an arm64
# machine, or set CC to an aarch64 cross compiler. Added in the AI-Century fork (O10).
build-linux-nvidia-arm64:
	CGO_ENABLED=1 GOOS=linux GOARCH=arm64 go build $(GO_BUILD_FLAGS) -tags nvlink -o bin/agent-linux-nvidia-arm64 ./cmd/agent

# Linux arm64: Ethernet + InfiniBand + NVLink, cgo. Added in the AI-Century fork (O10).
build-linux-full-arm64:
	CGO_ENABLED=1 GOOS=linux GOARCH=arm64 go build $(GO_BUILD_FLAGS) -tags "infiniband nvlink" -o bin/agent-linux-full-arm64 ./cmd/agent

# amd64 names for the same builds, so CI can pick builds by architecture (O10).
build-linux-amd64:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GO_BUILD_FLAGS) -o bin/agent-linux-amd64 ./cmd/agent
build-linux-ib-amd64:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build $(GO_BUILD_FLAGS) -tags infiniband -o bin/agent-linux-ib-amd64 ./cmd/agent
build-linux-nvidia-amd64: build-linux-nvidia
	cp bin/agent-linux-nvidia bin/agent-linux-nvidia-amd64
build-linux-full-amd64: build-linux-full
	cp bin/agent-linux-full bin/agent-linux-full-amd64

# Rust collector, static musl (no libc at run time). Added in the AI-Century fork (O10).
rust-amd64:
	cargo build --locked --release --manifest-path rust/Cargo.toml --target x86_64-unknown-linux-musl
	mkdir -p bin && cp rust/target/x86_64-unknown-linux-musl/release/netprof bin/netprof-linux-amd64
rust-arm64:
	cargo build --locked --release --manifest-path rust/Cargo.toml --target aarch64-unknown-linux-musl
	mkdir -p bin && cp rust/target/aarch64-unknown-linux-musl/release/netprof bin/netprof-linux-arm64

# Run a built collector for 3 s on this host and check its output (O10), e.g.
#   make smoke BIN=bin/agent-linux-arm64
smoke:
	python3 scripts/ci/smoke.py $(BIN)

# Linux: Ethernet + NVLink/DCGM (requires CGO_ENABLED=1; go-dcgm loads libdcgm at run time)
build-linux-nvidia:
	CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build $(GO_BUILD_FLAGS) -tags nvlink -o bin/agent-linux-nvidia ./cmd/agent

# Linux: Ethernet + InfiniBand + NVLink (full)
build-linux-full:
	CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build $(GO_BUILD_FLAGS) -tags "infiniband nvlink" -o bin/agent-linux-full ./cmd/agent

# Run unit tests (darwin tags active; linux-tagged files are skipped)
test:
	go test ./...

# Run unit tests including the infiniband-tagged ones (Linux only; fake sysfs, no HCA needed)
test-linux-ib:
	go test -tags infiniband ./...

# Run the nvlink-tagged tests (Linux, cgo; fake DCGM source, no GPU or DCGM install needed)
test-nvlink:
	CGO_ENABLED=1 go test -tags "infiniband nvlink" ./...

# Compile-check infiniband-tagged files without running (needs GOOS=linux)
vet-linux-ib:
	GOOS=linux go vet -tags infiniband ./...

# Compile-check nvlink-tagged files without running (needs GOOS=linux + CGO)
vet-linux-nvidia:
	CGO_ENABLED=1 GOOS=linux go vet -tags nvlink ./...
