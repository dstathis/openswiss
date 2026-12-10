IMAGE  := dstathis/openswiss
TAG    := $(or $(IMAGE_TAG),latest)

## ── Build & Push ───────────────────────────────────────

.PHONY: build push pull

build: ## Build the Docker image
	docker build -t $(IMAGE):$(TAG) .

push: build ## Build and push the Docker image to Docker Hub
	docker push $(IMAGE):$(TAG)

pull: ## Pull the Docker image from Docker Hub
	docker pull $(IMAGE):$(TAG)

## ── Local Development ──────────────────────────────────

.PHONY: setup dev dev-down dev-logs

setup: ## Create .env with a generated POSTGRES_PASSWORD (first-time setup)
	@test ! -f .env || (echo "ERROR: .env already exists; refusing to overwrite" && exit 1)
	@cp .env.example .env
	@PASS=$$(LC_ALL=C tr -dc 'A-Za-z0-9' </dev/urandom | head -c 32); \
		sed -i "s|^POSTGRES_PASSWORD=.*|POSTGRES_PASSWORD=$$PASS|" .env
	@echo "Wrote .env with a generated POSTGRES_PASSWORD. Edit it to add SMTP / DOMAIN before running 'make dev' or 'make deploy'."

dev: ## Start all services locally (self-signed TLS on localhost)
	@test -f .env || (echo "ERROR: .env not found. Run 'make setup' first." && exit 1)
	docker compose up -d

dev-down: ## Stop local services
	docker compose down

dev-logs: ## Tail logs from all services
	docker compose logs -f

## ── Production Deploy ──────────────────────────────────

.PHONY: deploy deploy-down deploy-logs

deploy: ## Deploy to production (set DOMAIN in .env)
	@test -f .env || (echo "ERROR: .env not found. Run 'make setup' first." && exit 1)
	docker compose up -d --pull always

deploy-down: ## Stop production services
	docker compose down

deploy-logs: ## Tail production logs
	docker compose logs -f

## ── Go Development ─────────────────────────────────────

TEST_DB_CONTAINER := openswiss-test-db
TEST_DB_USER      := openswiss_test
TEST_DB_PASS      := openswiss_test
TEST_DB_NAME      := openswiss_test
TEST_DB_PORT      := 5433
TEST_DATABASE_URL := postgres://$(TEST_DB_USER):$(TEST_DB_PASS)@localhost:$(TEST_DB_PORT)/$(TEST_DB_NAME)?sslmode=disable
COVERAGE_OUT      := coverage.out

.PHONY: run migrate test test-unit test-integration test-load test-db-up test-db-down coverage lint fmt

run: ## Run the server locally (requires DATABASE_URL; run `make migrate` first)
	go run . serve

migrate: ## Apply database migrations locally (requires DATABASE_URL)
	go run . migrate

# The default test target runs BOTH suites. Most of this project's tests are
# behind the `integration` build tag, so a unit-only run reports success while
# leaving the majority of the suite unexecuted — that is how a NULL-handling
# bug in db.RecordFailedLogin once reached production. Use `test-unit` for the
# fast inner loop, but `test` is what "all tests pass" means.
#
# The unit pass runs first purely to fail fast: a build tag only adds files, so
# the tagged run below re-executes the untagged tests anyway.
test: test-db-up ## Run all tests: unit + integration (needs docker)
	go test ./... -count=1 && \
		TEST_DATABASE_URL=$(TEST_DATABASE_URL) go test -tags integration -p 1 -count=1 ./...; \
	status=$$?; $(MAKE) test-db-down; exit $$status

test-unit: ## Run unit tests only (fast; skips ~480 integration tests)
	go test ./... -count=1

test-db-up:
	@command -v docker >/dev/null 2>&1 || { \
		echo "ERROR: docker is required for integration tests (test DB on port $(TEST_DB_PORT))."; \
		echo "       Install docker, or run 'make test-unit' for the unit suite only."; \
		exit 1; }
	@docker start $(TEST_DB_CONTAINER) 2>/dev/null || \
		docker run -d --name $(TEST_DB_CONTAINER) \
			-e POSTGRES_USER=$(TEST_DB_USER) \
			-e POSTGRES_PASSWORD=$(TEST_DB_PASS) \
			-e POSTGRES_DB=$(TEST_DB_NAME) \
			-p $(TEST_DB_PORT):5432 \
			postgres:18
	@until docker exec $(TEST_DB_CONTAINER) pg_isready -U $(TEST_DB_USER) -q 2>/dev/null; do sleep 0.2; done

test-db-down:
	@docker rm -f $(TEST_DB_CONTAINER) 2>/dev/null || true

test-integration: test-db-up ## Run integration tests (auto-creates test DB)
	TEST_DATABASE_URL=$(TEST_DATABASE_URL) go test -tags integration -p 1 ./...; \
	status=$$?; $(MAKE) test-db-down; exit $$status

test-load: test-db-up ## Run 5000-player load test (auto-creates test DB)
	TEST_DATABASE_URL=$(TEST_DATABASE_URL) go test -tags loadtest -v -timeout 10m ./internal/engine/; \
	status=$$?; $(MAKE) test-db-down; exit $$status

# A build tag only ever adds files, so `-tags integration` compiles the untagged
# unit tests as well. One tagged run therefore produces a complete profile for
# the whole suite, with no profiles to merge.
coverage: test-db-up ## Report statement coverage across both suites
	TEST_DATABASE_URL=$(TEST_DATABASE_URL) go test -tags integration -p 1 -count=1 \
		-coverpkg=./... -coverprofile=$(COVERAGE_OUT) ./...; \
	status=$$?; $(MAKE) test-db-down; \
	if [ $$status -ne 0 ]; then exit $$status; fi; \
	go tool cover -func=$(COVERAGE_OUT) | tail -n 1
	@echo
	@echo "  per-function:  go tool cover -func=$(COVERAGE_OUT)"
	@echo "  uncovered:     go tool cover -func=$(COVERAGE_OUT) | grep ' 0.0%'"
	@echo "  browser:       go tool cover -html=$(COVERAGE_OUT)"

lint: ## Run go vet and check formatting
	go vet ./...
	@unformatted=$$(gofmt -l .); \
	if [ -n "$$unformatted" ]; then \
		echo "ERROR: these files are not gofmt-clean (run 'make fmt'):"; \
		echo "$$unformatted" | sed 's/^/  /'; \
		exit 1; \
	fi

fmt: ## Format Go source files
	gofmt -w .

## ── Demo Environment ───────────────────────────────────

# A throwaway database preloaded with a realistic tournament history, for
# trying the UI by hand. Deliberately on its own port and container so that
# `make test-integration` (5433) can never wipe it, and so it does not collide
# with the compose stack from `make dev`.
#
# Note this runs the server from source, unlike `make dev` which runs the
# published Docker image.

DEMO_DB_CONTAINER := openswiss-demo-db
DEMO_DB_USER      := openswiss_demo
DEMO_DB_PASS      := openswiss_demo
DEMO_DB_NAME      := openswiss_demo
DEMO_DB_PORT      := 5434
DEMO_DATABASE_URL := postgres://$(DEMO_DB_USER):$(DEMO_DB_PASS)@localhost:$(DEMO_DB_PORT)/$(DEMO_DB_NAME)?sslmode=disable
DEMO_LISTEN       := :8080

.PHONY: demo demo-seed demo-db-up demo-db-down

demo: demo-seed ## Serve a demo instance with seeded tournaments on port 8080
	@echo
	@echo "  OpenSwiss demo → http://localhost$(DEMO_LISTEN)"
	@echo "  Sign in as dylan@openswiss.test (password: password123), then click Stats."
	@echo "  Ctrl-C to stop; \`make demo-db-down\` to delete the demo database."
	@echo
	DATABASE_URL=$(DEMO_DATABASE_URL) \
		SECURE_COOKIES=false \
		BASE_URL=http://localhost$(DEMO_LISTEN) \
		LISTEN_ADDR=$(DEMO_LISTEN) \
		go run . serve

demo-seed: demo-db-up ## Rebuild the demo dataset (destructive; wipes the demo database)
	DATABASE_URL=$(DEMO_DATABASE_URL) go run . migrate
	DATABASE_URL=$(DEMO_DATABASE_URL) go run ./cmd/devseed

demo-db-up:
	@docker start $(DEMO_DB_CONTAINER) 2>/dev/null || \
		docker run -d --name $(DEMO_DB_CONTAINER) \
			-e POSTGRES_USER=$(DEMO_DB_USER) \
			-e POSTGRES_PASSWORD=$(DEMO_DB_PASS) \
			-e POSTGRES_DB=$(DEMO_DB_NAME) \
			-p $(DEMO_DB_PORT):5432 \
			postgres:18
	@until docker exec $(DEMO_DB_CONTAINER) pg_isready -U $(DEMO_DB_USER) -q 2>/dev/null; do sleep 0.2; done

demo-db-down: ## Stop and delete the demo database
	@docker rm -f $(DEMO_DB_CONTAINER) 2>/dev/null || true

## ── Database ───────────────────────────────────────────

.PHONY: db-shell promote-admin verify-user

PG_USER := $(or $(POSTGRES_USER),openswiss)

db-shell: ## Open a psql shell to the compose database
	docker compose exec db psql -U $(PG_USER)

promote-admin: ## Promote a user to admin (requires EMAIL)
	@test -n "$(EMAIL)" || (echo "ERROR: EMAIL is required, e.g. make promote-admin EMAIL=you@example.com" && exit 1)
	docker compose exec db psql -U $(PG_USER) -c \
		"UPDATE users SET roles = '{player,organizer,admin}' WHERE email = '$(EMAIL)';"

verify-user: ## Force a user's email to verified (requires EMAIL)
	@test -n "$(EMAIL)" || (echo "ERROR: EMAIL is required" && exit 1)
	docker compose exec db psql -U $(PG_USER) -c \
		"UPDATE users SET email_verified_at = now() WHERE email = '$(EMAIL)';"

## ── Misc ───────────────────────────────────────────────

.PHONY: clean help

clean: ## Remove build artifacts and stopped containers
	rm -f openswiss
	docker compose down --rmi local -v --remove-orphans 2>/dev/null || true

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-20s\033[0m %s\n", $$1, $$2}'

.DEFAULT_GOAL := help
