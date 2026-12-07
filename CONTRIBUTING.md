# Contributing

Open an issue for a bug or a request. Pull requests are welcome.

You need Go 1.25 or later, [Task](https://taskfile.dev) and golangci-lint:

```sh
task test:race
task lint
```

To try a command offline, run the stand-in API the tests use:

```sh
go run ./internal/apitest/serve
```

Then, in another terminal:

```sh
env SPARKLE_API_KEY=spk_test_mock SPARKLE_BASE_URL=http://127.0.0.1:8099/public/v1 go run ./cmd/sparkle chat
```

The stand-in refuses any request that `openapi.yaml`, the public API's spec, doesn't allow. `task spec`
fetches the current one and runs the tests against it.

To change the Go SDK too, clone [sparkle-go](https://github.com/sparklecomputer/sparkle-go) beside this
repository and pass `dev.work` to any task or Go command:

```sh
env GOWORK=$PWD/dev.work task test
```

`internal/micpage/assets/sdk.js` is the browser entry of `@sparklecomputer/sdk`. To update it, clone
[sparkle-node](https://github.com/sparklecomputer/sparkle-node) beside this repository and run
`scripts/bundle-sdk.sh`, which needs [Bun](https://bun.sh).

## Release

1. Add the version to `CHANGELOG.md`.
2. Try the build with `task release:snapshot`, which publishes nothing.
3. Push a tag such as `v0.1.0`.
4. Run `task release` with a `GITHUB_TOKEN` that can write to this repository and to
   `sparklecomputer/homebrew-tap`. It publishes the binaries and updates the Homebrew cask.
