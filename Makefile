# OSS 모노레포 빌드 및 검증 타깃
BINARY := bin/oss

.PHONY: build test test-race vet clean

build:
	go build -o $(BINARY) ./cmd/oss

test:
	go test ./...

test-race:
	go test -race ./...

vet:
	go vet ./...

clean:
	rm -rf bin
