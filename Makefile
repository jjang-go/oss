# OSS 모노레포 빌드 및 검증 타깃
BINARY := bin/oss
SERVER_BINARY := bin/oss-server
MOUNT_BINARY := bin/oss-mount
INT_COMPOSE := test/integration/docker-compose.yml

.PHONY: build build-server build-mount web-build web-build-desktop test test-race vet test-integration-up test-integration test-integration-down clean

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

test-integration-up:
	docker compose -f $(INT_COMPOSE) up -d

test-integration:
	go test -tags integration -race -v -timeout 5m ./test/integration/...

test-integration-down:
	docker compose -f $(INT_COMPOSE) down -v

clean:
	rm -rf bin web/dist
