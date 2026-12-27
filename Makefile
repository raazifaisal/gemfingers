.PHONY: build build-bundled test clean

build:
	mkdir -p bin
	go build -o bin/gemfingers ./cmd/gemfingers

build-bundled:
	./scripts/fetch-cloudflared.sh
	mkdir -p bin
	go build -tags embed_cloudflared -o bin/gemfingers ./cmd/gemfingers

test:
	go test ./...

clean:
	rm -f bin/gemfingers internal/tunnel/embedded/cloudflared.gz
