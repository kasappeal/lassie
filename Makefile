.PHONY: test unit-tests integration-tests check

unit-tests:
	go test ./...

integration-tests:
	go test -tags integration ./...

test: unit-tests integration-tests

check:
	go vet ./... && go test ./...
