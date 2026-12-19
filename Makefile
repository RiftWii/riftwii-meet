# SPDX-License-Identifier: GPL-3.0-or-later
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

.PHONY: build linux test
build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o riftwii-meet ./cmd/riftwii-meet

# Cross-build for the Linux server from any machine.
linux:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o riftwii-meet-linux-amd64 ./cmd/riftwii-meet

test:
	go vet ./...
	go test -race -count=1 ./...
	go test ./proto -run '^$$' -fuzz FuzzDecode -fuzztime 10s
