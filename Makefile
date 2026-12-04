.PHONY: help build test lint install clean eval-plan eval

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  %-12s %s\n", $$1, $$2}'

build: ## Build the plancritic binary
	go build -o ./bin/plancritic ./cmd/plancritic

test: ## Run all tests
	go test ./...

lint: ## Run golangci-lint
	golangci-lint run

install: ## Install plancritic to GOPATH/bin
	go install ./cmd/plancritic

clean: ## Remove build artifacts
	rm -f plancritic

EVAL_FLAGS ?=

eval-plan: ## List the eval's reviews without calling a model
	go run ./cmd/plancritic-eval --dry-run $(EVAL_FLAGS)

eval: ## Run the eval (billed model calls; set EVAL_FLAGS="--models ...")
	go run ./cmd/plancritic-eval $(EVAL_FLAGS)
