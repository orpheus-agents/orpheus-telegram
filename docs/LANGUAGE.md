# Connector message catalogs

`internal/localize.Load` reads `TELEGRAM_LANGUAGE` once when it creates
a catalog. It defaults to English (`en`) if the variable is absent.
Set it to `ru` for Russian. An empty or unsupported value returns an error.

Use the same catalog for all bots, including replies to `/id` outside
a workflow. Only render connector messages through this catalog. Pass
user messages, agent comments and final answers through unchanged.

Test the catalog with `go test ./internal/localize`.
