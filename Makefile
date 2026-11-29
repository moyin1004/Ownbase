.PHONY: web build test run

web:
	cd web && npm ci && npm run build

build: web
	go build -o ownbase ./cmd/ownbase

test:
	cd web && npm run check
	go test ./...
	go vet ./...

run: build
	./ownbase -data ./data
