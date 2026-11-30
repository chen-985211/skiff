.PHONY: run dev test test-browser test-integration test-race format-check check-i18n check-diagnostics check-ui check package

run:
	go run ./cmd/skiff

dev:
	go tool mygo dev -sign -

test:
	go test ./tests/unit/... ./tests/contract/...

test-browser:
	go test -count=1 -tags 'integration browser' ./tests/integration/transfer -run '^TestBrowserExtensionAcceptance$$' -v

test-integration:
	go test -tags integration ./tests/integration/... -v

test-race:
	go test -race -timeout=30m -tags integration ./...

format-check:
	@test -z "$$(gofmt -l cmd internal tests)" || (gofmt -l cmd internal tests; exit 1)

check-i18n:
	go test -count=1 ./tests/contract -run '^TestI18n'
	go test -count=1 ./tests/unit/transfer -run '^TestRenderLocalized'

check-diagnostics:
	go test -count=1 ./tests/contract -run '^TestDiagnosticsPolicy'
	go test ./tests/unit/platform

check-ui:
	go test -count=1 ./tests/contract -run '^TestInterfacePolicy'
	go test ./tests/unit/transfer

check: format-check
	node --test tests/unit/browser/*.test.mjs
	go vet -tags integration ./...
	go test -run '^TestRender' -tags integration ./...
	go test -race -timeout=30m -skip '^TestRender' -tags integration ./...
	go build -o build/skiff ./cmd/skiff

package:
	go tool mygo build -skip-dmg
