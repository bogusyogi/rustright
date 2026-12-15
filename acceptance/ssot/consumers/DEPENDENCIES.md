# Real consumer dependencies

The consumer suite loads production RightKit source at the requested exact
candidate. It does not replace `spawn`, gate replies or archive readers.

The generated plan reader requires the package's actual `smol-toml` dependency.
The runner downloads version 1.9.1 from its npm registry tarball, verifies the
registry SHA-512 integrity, retains the metadata and archive, and extracts it
only under the disposable test package and ignored source `node_modules`.

The executable gate and standard must be supplied with `--gate` and `--standard`.
Native Rust toolchain controls require actual Rustup on PATH and Cargo 1.100.1.
No test interprets a missing native environment as a passing regression.
