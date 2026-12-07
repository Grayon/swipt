# swipt

## Introduction

@README.md

## Commands

`bun dev` prints its commands with their arguments; `swipt [COMMAND...] --help` does the same for the CLI.

- `bun dev install [-d NAME|UDID]` - Build Swipt, install it on the device, and set it up like `swipt sideload install`
- `bun dev frameworks` - Install the React Native frameworks
- `bun run --cwd cli strings` - Check `cli/locales` against the CLI and builder sources
- `bun run --cwd builder build` - Build `@swipt/builder`
- `bun typecheck` - Type-check builder and dev
- `make lib` - Build the SDK runtime and libswipt
- `make build_android` - Build libswipt and the runtime bundle for Android, and the Debug Android app
- `make driver` / `make drivers` - Build `swipt` and `swipt-driver` for this computer / for every release target
- `make build_ios` / `make build_macos` - Build the Debug app
- `make runtime_bundle` - Bundle the Swiplet UI runtime
- `make build_ios_ipa` - Build Swipt.ipa and the jailbreak debs
- `make proto` - Regenerate the gRPC code
- `make strings_android` - Regenerate the Android translations from `Swipt/Resources/*.xcstrings` and `android/app/Localizable.xcstrings`
- `make fmt` - Format the sources
- `make lint` - Lint Go
