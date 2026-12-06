# Friends' relay on Fly.io

The fork's clients dial `wss://ta-friends-relay.fly.dev/relay`
(`defaultOnlineServer`). This relay speaks hosted protocol 9, which adds
online game speed and lobby spectators (DESIGN_MULTIPLAYER §16.9); the
upstream relay has neither. A spectator needs this relay and a client with
the Spectate button; players on older clients are unaffected.

Deploy from the repository root:

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags='-s -w' -o deploy/fly/nanolathe-server ./cmd/nanolathe-server
fly deploy deploy/fly --config deploy/fly/fly.toml --ha=false
curl https://ta-friends-relay.fly.dev/healthz
go run ./cmd/nanolathe-relay-check
```

Keep one machine (`--ha=false`). A deploy restarts the relay, which ends
running matches after its 100 s drain, so deploy between play sessions.
