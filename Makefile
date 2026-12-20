.PHONY: all test unit-tests integration-tests check install

all: check install

unit-tests:
	go test ./...

integration-tests:
	go test -tags integration ./...

test: unit-tests integration-tests

check:
	go vet ./... && go test ./...

install:
	go mod download
	mkdir -p $(HOME)/.local/bin
	go build -ldflags="-s -w" -o $(HOME)/.local/bin/lassie ./cmd/lassie
