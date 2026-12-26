APP     := tickd
VERSION ?= 0.14.0
GO      ?= go
PYTHON  ?= python3
COMPOSE  = docker compose -f compose.yaml -f compose.dev.yaml

.PHONY: build run test test-race fmt vet vulncheck checkins-test scripts-test check test-e2e docker-build up deploy down logs release-check clean

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o bin/$(APP) ./cmd/tickd

run:
	$(GO) run ./cmd/tickd

test:
	$(GO) test ./...

test-race:
	CGO_ENABLED=1 $(GO) test -race ./...

fmt:
	gofmt -w .

vet:
	$(GO) vet ./...

vulncheck:
	$(GO) run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

checkins-test:
	$(PYTHON) -m py_compile checkins/*/checkin.py
	$(PYTHON) -m unittest discover -s checkins -p 'test_*.py'

scripts-test:
	$(PYTHON) -m unittest discover -s scripts -p 'test_*.py'

check: fmt vet test checkins-test scripts-test

test-e2e: build
	@set -euo pipefail; \
	workdir=$$(mktemp -d); \
	pid=""; \
	cleanup() { if [ -n "$$pid" ]; then kill "$$pid" 2>/dev/null || true; wait "$$pid" 2>/dev/null || true; fi; rm -rf "$$workdir"; }; \
	trap cleanup EXIT; \
	mkdir -p "$$workdir/logs" "$$workdir/work" "$$workdir/checkins"; \
	TICKD_HTTP_ADDR=127.0.0.1:18080 \
	TICKD_DB_PATH="$$workdir/tickd.db" \
	TICKD_LOG_DIR="$$workdir/logs" \
	TICKD_WORK_DIR="$$workdir/work" \
	TICKD_CHECKIN_DIR="$$workdir/checkins" \
	TICKD_ADMIN_KEY=01234567890123456789012345678901 \
	TICKD_SECRET_KEY=00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff \
	./bin/tickd >"$$workdir/server.log" 2>&1 & \
	pid=$$!; \
	for i in $$(seq 1 30); do if curl -fsS http://127.0.0.1:18080/readyz >/dev/null 2>&1; then break; fi; sleep 1; done; \
	curl -fsS http://127.0.0.1:18080/readyz >/dev/null; \
	TICKD_BASE_URL=http://127.0.0.1:18080 \
	TICKD_ADMIN_KEY=01234567890123456789012345678901 \
	$(PYTHON) scripts/e2e_test.py

docker-build:
	$(COMPOSE) build

# 本地开发：允许从源码构建镜像，并以当前用户身份写入 ./data。
up:
	@mkdir -p data
	$(COMPOSE) up -d --build

# 生产部署：只拉取 GHCR 上已发布的固定版本镜像，禁止本地构建。
deploy:
	docker compose pull
	docker compose up -d

down:
	$(COMPOSE) down

logs:
	$(COMPOSE) logs -f --tail=100

release-check:
	$(PYTHON) scripts/check_release_version.py --version v$(VERSION)

clean:
	rm -rf bin
