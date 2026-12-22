#!/bin/sh

set -e
export GOTOOLCHAIN=local
# Automatically get the current environment's GOARCH; if not defined, use the detected system architecture
GOARCH=${GOARCH:-$(go env GOARCH)}
DOCS="true"
# Safely remove the old release directory
rm -rf release

# Set Go environment variables
go env -w GO111MODULE=on
go env -w GOPROXY=https://goproxy.cn,direct
go env -w CGO_ENABLED=1
go env -w GOOS=linux
go env -w GOARCH=${GOARCH}


# Generate the OpenAPI documentation if DOCS is not empty
if [ -n "${DOCS}" ]; then
    echo "Generating OpenAPI documentation..."
    # The generator runs on this host. A cross GOOS/GOARCH set above (or left
    # over in the Go environment file) would make `go run` fail with an exec
    # format error, so force the host values for this invocation only; the
    # final build below still targets the requested GOARCH.
    GOOS=$(go env GOHOSTOS) GOARCH=$(go env GOHOSTARCH) go run ./cmd/openapigen
else
    echo "Skipping OpenAPI documentation generation because DOCS is empty."
fi

# Package the official Swagger UI assets.
(
    cd swagger-ui
    bun install --frozen-lockfile --ignore-scripts
    bun run build
)

# Compile the Go code and output it to the release directory
go build -tags timberjack_nozstd -o release/apimain cmd/apimain.go

# Copy resource files to the release directory
cp -ar resources release/
cp -ar docs release/
cp -ar conf release/

# Create necessary directory structures
mkdir -p release/data
mkdir -p release/runtime

echo "Build and setup completed successfully."
