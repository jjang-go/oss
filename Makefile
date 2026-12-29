# OSS 모노레포 빌드 및 검증 타깃
BINARY := bin/oss
SERVER_BINARY := bin/oss-server

.PHONY: build build-server web-build web-build-desktop test test-race vet clean

build:
	go build -o $(BINARY) ./cmd/oss

build-server:
	go build -o $(SERVER_BINARY) ./cmd/oss-server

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
