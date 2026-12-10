install:
	go build -o ~/.local/bin/lai .

test:
	go vet ./... && go test ./...

.PHONY: install test
