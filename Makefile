# OpenQuasar — сборка и тесты.
# Go берётся из PATH или локального тулчейна (OQ-A24).

GO ?= go

export GOFLAGS ?= -mod=mod -buildvcs=false
export GOTOOLCHAIN ?= local
export GOWORK := off

VERSION ?= $(shell cat VERSION 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.buildVersion=$(VERSION)
BIN := bin

.PHONY: all build server client cli telemetry test e2e cross clean fmt vet docker verify check-secrets matrix-check package verify-archive

all: build test

verify: fmt-check vet test e2e matrix-check check-secrets
	@echo "===> verify PASSED: all checks and tests succeeded"

matrix-check:
	@echo "===> Verifying compatibility matrix..."
	$(GO) run tools/matrix_gen/main.go -check

check-secrets:
	@echo "===> Checking tracked files for private keys and unredacted secrets..."
	@status=0; git grep -IlE -e '^[[:space:]]*-----BEGIN ([A-Z0-9]+ )*PRIVATE KEY-----' -- . || status=$$?; \
		test "$$status" -eq 1
	$(GO) test ./tools -run CheckSecrets -count=1

build: server client cli telemetry

.PHONY: check-yass
check-yass:
	$(GO) run ./tools/package -check-yass

server: check-yass
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/openquasar-server ./server/cmd/openquasar-server

client: check-yass
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/openquasar-client ./client/cmd/openquasar-client

cli: check-yass
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/openquasar-cli ./server/cmd/openquasar-cli

telemetry: check-yass
	$(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/openquasar-telemetry ./client/cmd/openquasar-telemetry

# Кросс-сборка для целевых платформ (ЧАСТЬ XII: Ubuntu/Windows/Linux ARM64).
cross: export CGO_ENABLED = 0
cross: check-yass
	GOOS=linux   GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/openquasar-server-linux-amd64   ./server/cmd/openquasar-server
	GOOS=linux   GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/openquasar-client-linux-amd64   ./client/cmd/openquasar-client
	GOOS=linux   GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/openquasar-cli-linux-amd64      ./server/cmd/openquasar-cli
	GOOS=linux   GOARCH=arm64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/openquasar-server-linux-arm64   ./server/cmd/openquasar-server
	GOOS=linux   GOARCH=arm64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/openquasar-client-linux-arm64   ./client/cmd/openquasar-client
	GOOS=linux   GOARCH=arm64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/openquasar-telemetry-linux-arm64 ./client/cmd/openquasar-telemetry
	# ARM32 (GOARM=7) - архитектура оригинальных бинарников Станции (EV-0001: ELF32/ARM)
	GOOS=linux   GOARCH=arm   GOARM=7 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/openquasar-client-linux-armhf   ./client/cmd/openquasar-client
	GOOS=linux   GOARCH=arm   GOARM=7 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/openquasar-telemetry-linux-armhf ./client/cmd/openquasar-telemetry
	GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/openquasar-server.exe          ./server/cmd/openquasar-server
	GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/openquasar-client.exe          ./client/cmd/openquasar-client
	GOOS=windows GOARCH=amd64 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o $(BIN)/openquasar-cli.exe             ./server/cmd/openquasar-cli

test:
	$(GO) test ./... -count=1

e2e:
	$(GO) test ./tests/e2e/ -v -count=1

fmt-check:
	$(GO) run ./tools/fmtcheck

vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

clean:
	rm -rf $(BIN)

docker: check-yass
	docker build -t openquasar:$(VERSION) -f deployments/Dockerfile .

export-source: package

# Каноническая упаковка: ЕДИНСТВЕННЫЙ поддерживаемый способ создать
# передаваемый ZIP (релиз, аудит, публикация). Ручное архивирование каталога
# (проводник/IDE) ЗАПРЕЩЕНО политикой: .gitignore и .dockerignore на такие
# архивы не действуют, и рабочие базы (openquasar.db, WAL/SHM) попадали в
# архив (задача №6). Упаковщик собирает ZIP по allow-list исходников,
# отсекает пользовательские данные и секреты deny-листом и ОБЯЗАТЕЛЬНО
# выполняет отрицательную верификацию готового архива.
package:
	$(GO) run ./tools/package

# Повторная отрицательная проверка существующего архива (для аудита).
# Пример: make verify-archive ARCHIVE=OpenQuasar-v1.0.0-source.zip
verify-archive:
	@test -n "$(ARCHIVE)" || { echo "usage: make verify-archive ARCHIVE=path/to/archive.zip"; exit 1; }
	$(GO) run ./tools/package -verify-only "$(ARCHIVE)"



.PHONY: panel panel-verify
panel:
	npm --prefix web ci
	npm --prefix web run embed

panel-verify:
	npm --prefix web ci
	npm --prefix web run check
	npm --prefix web test
	npm --prefix web run verify:embed
