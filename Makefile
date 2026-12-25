SHELL := /bin/sh

GO ?= go
NPM ?= npm
CGO_ENABLED ?= 0
BACKEND_BIN ?= backend/bin
BACKEND_BIN_ABS := $(abspath $(BACKEND_BIN))

.PHONY: help dev-backend dev-frontend migrate seed-demo test test-backend test-frontend \
	build build-backend build-api build-worker build-webserve build-frontend \
	check-frontend-artifacts icons check clean

help:
	@echo "make dev-backend   — jalankan Go API di 127.0.0.1:8080"
	@echo "make dev-frontend  — jalankan Vite dev server (port 5173)"
	@echo "make migrate       — terapkan migrasi DB dengan timeout startup"
	@echo "make test          — test backend dan frontend"
	@echo "make build         — build api+worker+webserve dan frontend"
	@echo "make icons         — regenerasi ikon PWA secara deterministik"

dev-backend:
	cd backend && HTTP_ADDR=127.0.0.1:8080 $(GO) run ./cmd/api

dev-frontend: icons
	cd frontend && $(NPM) run dev

migrate:
	cd backend && $(GO) run ./cmd/api -migrate-only

seed-demo:
	cd backend && $(GO) run ./cmd/seed

test: test-backend test-frontend

test-backend:
	cd backend && $(GO) test ./... -count=1

test-frontend:
	bash scripts/test-frontend.sh

build: build-backend build-frontend

build-backend: build-api build-worker build-webserve

build-api:
	mkdir -p $(BACKEND_BIN)
	cd backend && CGO_ENABLED=$(CGO_ENABLED) $(GO) build -trimpath -buildvcs=false -o $(BACKEND_BIN_ABS)/flowcbt-api ./cmd/api

build-worker:
	mkdir -p $(BACKEND_BIN)
	cd backend && CGO_ENABLED=$(CGO_ENABLED) $(GO) build -trimpath -buildvcs=false -o $(BACKEND_BIN_ABS)/flowcbt-worker ./cmd/worker

build-webserve:
	mkdir -p $(BACKEND_BIN)
	cd backend && CGO_ENABLED=$(CGO_ENABLED) $(GO) build -trimpath -buildvcs=false -o $(BACKEND_BIN_ABS)/flowcbt-webserve ./cmd/webserve

build-frontend: icons
	cd frontend && $(NPM) run build

# Verifikasi artefak PWA dari checkout bersih; ikon memang tidak di-commit.
check-frontend-artifacts: icons
	cd frontend && $(NPM) run build && test -f dist/pwa-192.png && test -f dist/pwa-512.png && test -f dist/sw.js

icons:
	sh scripts/make-icons.sh

check: test build

clean:
	rm -rf $(BACKEND_BIN) frontend/dist
