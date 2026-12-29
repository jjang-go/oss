# OSS 모노레포 빌드 및 검증 타깃
BINARY := bin/oss
SERVER_BINARY := bin/oss-server
MOUNT_BINARY := bin/oss-mount

.PHONY: build build-server build-mount web-build web-build-desktop test test-race vet clean

build:
	go build -o $(BINARY) ./cmd/oss

build-server:
	go build -o $(SERVER_BINARY) ./cmd/oss-server

build-mount:
	go build -o $(MOUNT_BINARY) ./cmd/oss-mount

web-build:
	cd web && npm run build

web-build-desktop:
	cd web && npm run build:desktop

test:
	go test ./...

test-race:
	go test -race ./...

vet:
	go vet ./...

clean:
	rm -rf bin web/dist
