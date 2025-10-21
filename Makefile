BUILD_DIR = build

all: examples
	go build -o build/mcp-swap ./cmd/mcp-swap/mcp-swap.go

examples:
	go build -o $(BUILD_DIR)/wrongsum ./cmd/examples/wrongsum
	go build -o $(BUILD_DIR)/timemcp ./cmd/examples/timemcp
	go build -o $(BUILD_DIR)/envmcp ./cmd/examples/envmcp

# use cached test results while developing
test: examples
	go test -race -timeout 30s -short ./internal/...
	staticcheck ./internal/... || true

$(BUILD_DIR):
	mkdir -p $(BUILD_DIR)

.PHONY: all test examples
