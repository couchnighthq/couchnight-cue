# Commands assume the repository root is the working directory.
# VERSION is the plugin version Silo shows: the manifest's version plus the
# commit the file was built from.
VERSION ?= 0.1.0+$(shell git rev-parse --short HEAD 2>/dev/null || echo dev)

.PHONY: test vet package clean

test:
	go test ./...

vet:
	go vet ./...

# package builds the one file the owner uploads to Silo: a static Linux
# x86-64 binary, because our Silo runs Debian on x86-64.
package:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath \
		-ldflags "-s -w -X main.version=$(VERSION)" -o dist/couchnight-cue .

clean:
	rm -rf dist
