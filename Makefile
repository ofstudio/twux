# Запустить приложение в тестовой среде
dev:
	set -a && . ./.env.dev && set +a && exec go run ./cmd/twux

# Поднять туннель frp к локальному приложению
# https://github.com/fatedier/frp
# brew install frpc
tun:
	set -a && . ./.env.dev && set +a && exec frpc -c frpc.toml

# Запустить все тесты.
test:
	go test ./...

# Запустить все тесты с детектором гонок.
test-race:
	go test -race ./...
