# RightKit prerequisites

Follow the [preparation steps](../README.md) from a clean RustRight commit. The source loader requires Node 26.15.0 and the locked pnpm 12.29.0 dependency closure for shared, release, CI and onboarding packages. The pairing tool verifies the SHA-512 of smol-toml 1.9.1 before extracting it into the disposable checkout. Supply an already downloaded package using `--tgz` for a local replay.

The gate and the standard must be built from the same revision. Native compiler controls require a working Rustup toolchain with Cargo 1.100.1, clippy and rustfmt, Go 1.27.5, a C compiler, CMake and Git. The packaged tests exercise the executable and archive readers directly. A missing tool or unsupported host cannot produce a passing observation.
