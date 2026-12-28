# Gate release natives

The named macOS workspace builds one native per request. Without
`GATE_RELEASE_TARGET`, it builds the host binary. The release driver sets a
validated target for each of the five builds and checks the sealed receipt
before advancing to the next target. The Go source lives in `../src`.
