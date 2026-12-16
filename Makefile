.PHONY: build test cover lint

build:
	go build -o civiclevy ./cmd/civiclevy

test:
	go test ./...

cover:
	go test -coverprofile=coverage.out ./...

lint:
	golangci-lint run
