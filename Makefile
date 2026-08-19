BINARY_NAME=lmmtfy
BUILD_DIR=./bin
MAIN_PATH=./main.go

.PHONY: build clean install test deps lint vet fmt build-all run-sample help

# Build the binary
build: deps
	@echo "Building $(BINARY_NAME)..."
	@mkdir -p $(BUILD_DIR)
	@go build -o $(BUILD_DIR)/$(BINARY_NAME) $(MAIN_PATH)

# Install dependencies
deps:
	@echo "Installing dependencies..."
	@go mod download
	@go mod tidy

# Clean build artifacts
clean:
	@echo "Cleaning..."
	@rm -rf $(BUILD_DIR)
	@go clean

# Install binary to $GOPATH/bin
install: build
	@echo "Installing $(BINARY_NAME)..."
	@go install $(MAIN_PATH)

# Run tests
test:
	@echo "Running tests..."
	@go test -race ./...

# Format sources
fmt:
	@echo "Formatting..."
	@gofmt -w ./cmd ./pkg .

# Vet and lint, matching what CI runs
lint: vet
	@echo "Running staticcheck..."
	@go run honnef.co/go/tools/cmd/staticcheck@latest ./...

vet:
	@echo "Running go vet..."
	@go vet ./...

# Run with sample config
run-sample: build
	@echo "Running with sample config..."
	@./$(BUILD_DIR)/$(BINARY_NAME) --config config.yaml --dry-run --output-dir ./output

# Build for multiple platforms
build-all: deps
	@echo "Building for multiple platforms..."
	@mkdir -p $(BUILD_DIR)
	@GOOS=linux GOARCH=amd64 go build -o $(BUILD_DIR)/$(BINARY_NAME)-linux-amd64 $(MAIN_PATH)
	@GOOS=linux GOARCH=arm64 go build -o $(BUILD_DIR)/$(BINARY_NAME)-linux-arm64 $(MAIN_PATH)
	@GOOS=darwin GOARCH=amd64 go build -o $(BUILD_DIR)/$(BINARY_NAME)-darwin-amd64 $(MAIN_PATH)
	@GOOS=darwin GOARCH=arm64 go build -o $(BUILD_DIR)/$(BINARY_NAME)-darwin-arm64 $(MAIN_PATH)
	@GOOS=windows GOARCH=amd64 go build -o $(BUILD_DIR)/$(BINARY_NAME)-windows-amd64.exe $(MAIN_PATH)

# Show help
help:
	@echo "Available targets:"
	@echo "  build      - Build the binary"
	@echo "  deps       - Install dependencies"
	@echo "  clean      - Clean build artifacts"
	@echo "  install    - Install binary to GOPATH/bin"
	@echo "  test       - Run tests"
	@echo "  fmt        - Format sources"
	@echo "  vet        - Run go vet"
	@echo "  lint       - Run go vet and staticcheck"
	@echo "  run-sample - Run with sample config"
	@echo "  build-all  - Build for multiple platforms"
	@echo "  help       - Show this help"
