# 数据库进阶基础：事务、索引与并发修改

本仓库保存整门课程的最终 Go 项目，供完成课程后对照。学习时请先按正文在自己的项目里逐步编写；仓库不是课程步骤的替代品。

## 环境

- Go 1.25.7
- MySQL 8.0.18 或以上；推荐 MySQL 8.4 LTS
- 仅连接本机回环地址的课程练习库

程序只允许使用 `127.0.0.1` 或 `::1`。它不会连接官网数据库。完成前九篇后，练习库 `mszlu_tx_lab` 应包含 `stock`、`reservations` 两张表；迁移练习应先备份并恢复到新的 `mszlu_tx_restore` 库。

## Windows PowerShell

在项目目录执行：

```powershell
$env:DB_ADDR = '127.0.0.1:3306'
$env:DB_NAME = 'mszlu_tx_lab'
$env:DB_USER = 'tx_learner'
$env:DB_PASSWORD = '替换为本机练习账号密码'
go test -count=1 -v .
go vet ./...
go mod verify
go run . -op migrate
go run . -key req-final-10 -sku 101 -quantity 1
go run . -key req-final-10 -sku 101 -quantity 1
```

## macOS / Linux

在项目目录执行：

```sh
export DB_ADDR='127.0.0.1:3306'
export DB_NAME='mszlu_tx_lab'
export DB_USER='tx_learner'
export DB_PASSWORD='替换为本机练习账号密码'
go test -count=1 -v .
go vet ./...
go mod verify
go run . -op migrate
go run . -key req-final-10 -sku 101 -quantity 1
go run . -key req-final-10 -sku 101 -quantity 1
```

如果课程已经在恢复副本上执行迁移，把 `DB_NAME` 改为 `mszlu_tx_restore`。首次请求输出 `reserved`，再次使用完全相同的编号、商品和数量应输出 `replayed`，并返回相同的 `created_at`；名额只扣一次。

如果测试库不是全新的，测试会读取并核对现有数据。请勿把真实业务数据或生产凭据放入练习环境。
