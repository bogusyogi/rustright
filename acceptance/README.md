# SSOT regression suite — work in progress

This branch preserves the recovered seven-week source catalogue, executable test additions and tracker. It is a development checkpoint, **not a claim of complete regression coverage or native qualification**.

- Gate source baseline: `f2d28684787499ff03d26f75350e968aca9c5c74`.
- RightKit consumer baseline: `a8547f5adf51b4a3dfbe0a454de8d2a4935ad4e6`.
- `ssot/history/`: restored independent process and actual Rust compiler regression journeys.
- `ssot/upstream/`: frozen executable acceptance journeys retained independently of the gate implementation.
- `ssot/catalogue/`: original source links, relevance corrections and evidence-verifier tests.
- `ssot/consumers/`: real RightKit consumer bindings under active completion.
- `original-source/`: preserved 215 numbered and 77 overlapping annex records.

The runner integration, final catalogue regeneration, refreshed tracker and coordinated results are still being completed. Earlier development observations are not supplied here as current qualification. The generated HTML and CSV in this first checkpoint are explicitly the previous snapshot; the subsequent commit will regenerate them from all registered executable assertions.

No engine production implementation has been changed by this acceptance checkpoint. All further acceptance changes are committed on this branch.
