BINARY := terraform-provider-telegram

.PHONY: build test testacc testlive docs fmt lint snapshot install

build:
	go build -o $(BINARY) .
	go build -o telegram-auth ./cmd/telegram-auth

fmt:
	gofmt -w .
	terraform fmt -recursive examples

lint:
	@test -z "$$(gofmt -l .)" || (gofmt -l . && echo "gofmt needed" && exit 1)
	go vet ./...
	terraform fmt -check -recursive examples

# Unit tests only; the lifecycle tests are skipped without TF_ACC.
test:
	go test ./... -count=1

# The Terraform lifecycle tests against the in-memory fake. No Telegram account needed.
testacc:
	TF_ACC=1 go test ./... -count=1

# Against Telegram itself: creates and deletes one test supergroup. See internal/provider/live_test.go.
testlive:
	TF_ACC=1 TELEGRAM_LIVE_TEST=1 go test ./internal/provider -run TestLive -count=1 -v -timeout 20m

docs:
	go tool tfplugindocs generate --provider-name telegram

snapshot:
	goreleaser release --snapshot --clean --skip=sign,publish

# Build and put the provider where Terraform's implicit local mirror finds it.
install: build
	@v=0.0.0-dev; d=$$HOME/.terraform.d/plugins/registry.terraform.io/babakhanov/telegram/$$v/$$(go env GOOS)_$$(go env GOARCH); \
	mkdir -p $$d && cp $(BINARY) $$d/$(BINARY)_v$$v && echo "installed $$v to $$d"
