# legacy-go

The retired Go implementation of pr-manager. It is kept as a reference and for the Rust parity tests. The Rust port in `rust/` is the product.

The parity tests use `legacy-go/paritytools` and `legacy-go/testdata` (see `rust/scripts/parity.sh`, `rust/scripts/cli-parity.sh`, and `rust/crates/*/tests`).

## Build and test

```sh
cd legacy-go && go build ./... && go test ./...
```

## Build binaries

```sh
cd legacy-go
go build -o pr-manager .
go build -o pr-manager-daemon ./cmd/pr-manager-daemon
```

## Notify helper

```sh
legacy-go/scripts/build-notify-app.sh <out>
```
