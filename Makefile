# Short commands for the whole project. Run `make help` to list them.
# 项目快捷命令，`make help` 列出全部。
COMPOSE := docker compose -f deploy/docker-compose.yml
MYSQL   := $(COMPOSE) exec -T -e MYSQL_PWD=root mysql mysql -uroot

.PHONY: help up down migrate run build web test lint recon e2e loadtest

help:     ## list targets 列出命令
	@grep -E "^[a-z0-9]+:.*##" $(MAKEFILE_LIST) | sed "s/:.*##/ —/"
up:       ## start MySQL and wait until healthy 启动 MySQL 并等待就绪
	$(COMPOSE) up -d --wait
down:     ## stop MySQL (data kept) 停止 MySQL（数据保留）
	$(COMPOSE) down
migrate:  ## DROP + recreate arena and arena_test, apply schema (wipes data!) 重建两个库（会清空数据）
	@for db in arena arena_test; do \
	  echo "DROP DATABASE IF EXISTS $$db; CREATE DATABASE $$db;" | $(MYSQL) && \
	  $(MYSQL) $$db < migrations/001_init.sql && echo "migrated $$db" || exit 1; \
	done
run:      ## build and run the exchange on :8080 编译并运行
	go build -o bin/exchange ./cmd/exchange && ./bin/exchange
build:    ## compile everything 编译全部
	go build ./...
web:      ## start the Next.js dev server on :3000 启动前端
	cd web && pnpm dev
test:     ## all Go tests with the race detector 跑全部测试（带竞争检测）
	go test ./... -race -count=1 -p 1   # -p 1: packages share arena_test 各包共用测试库，串行跑
lint:     ## gofmt + go vet 格式和静态检查
	@test -z "$$(gofmt -l .)" || (gofmt -l . && exit 1)
	go vet ./...
recon:    ## print the reconciliation report 打印对账结果
	go run ./cmd/recon
e2e:      ## end-to-end: builds and starts its own server on :18080, needs a fresh arena DB 端到端（自己起服务）
	./scripts/e2e.sh
loadtest: ## k6 load test against `make run` (:8080; set BASE_URL for another) 压测
	k6 run -e BASE_URL=$${BASE_URL:-http://localhost:8080} loadtest/orders.js
