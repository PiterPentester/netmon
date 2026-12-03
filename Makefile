.PHONY: check deps format lint test run docker-build docker-run docker-scan

PROJECT_NAME := netmon
TAG := latest
IMAGE := $(PROJECT_NAME):$(TAG)

check: format lint test

deps:
	@go mod download

format:
	gofmt -w src/*.go

lint:
	go vet ./...

test:
	go test ./...

run:
	set -a; . ./.env; set +a; go run ./src

docker-build:
	docker build -t $(IMAGE) .

docker-scan:
	grype $(IMAGE)

docker-run:
	docker run -it --rm --name $(PROJECT_NAME) --env-file .env $(IMAGE)
