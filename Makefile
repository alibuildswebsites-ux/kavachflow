.PHONY: test test-race test-integration vulncheck build run migrate

test:
	go test ./...

test-race:
	go test -race ./...

test-integration:
	go test -tags=integration ./...

vulncheck:
	go run golang.org/x/vuln/cmd/govulncheck@v1.9.0 ./...

build:
	go build -buildvcs=false -o bin/kavachflow ./cmd/kavachflow

run:
	go run ./cmd/kavachflow

migrate:
	go run ./cmd/migrate
