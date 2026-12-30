# Behavioral replay of the 133 source checks

[Cases](cases.csv) preserves the full denominator. [Observations](evidence.csv) records the exact probe digest, host, job when applicable, revision & result. Each completed row requires a named failure on the broken revision and passes on the fix & the branch on each applicable host. The Mac & Dell columns pin each branch observation. Empty host cells indicate an excluded platform or incomplete replay. The original history register, static checks & earlier results remain separate.

For unresolved rows the three positions in each host field describe broken, fixed & branch. The codes are c for caught, p for pass, e for error, m for miss, ? for pending, - for missing probe & N for a platform exclusion. No partial triple counts.

Run from the repository root with published Gate on PATH.

```sh
python3 tools/history190/behavior_check.py
python3 tools/history190/replay.py --cases tools/history190/behavior/cases.csv --only H162 H179a --out /tmp/gate-cache-proof --single
```

The consolidated qualification workflow stages current Go cases in their real packages. Existing native journey selectors run in the full end-to-end suite. Cache probes execute the selected manifest command twice via Gate in a disposable project & count effects outside the module. They require a published Gate installation. H113a & H136 test compiler failures in historical journey packages. Their broken results require the specific compiler diagnostic. The runner removes one unrelated unused import for H136 using the exact preimage of 4fd96514. Affected Windows test snapshots use dbd0456b's one-line test callback repair. Both compatibility changes apply only to disposable copies. H308 uses 4e0e2e17, before the unrelated missing fmt import at 74aeb171. H132 tests the L1 journey binding and H145 runs the catalogue guard against a deliberately broken witness.

## RightKit L304

H125a was attributed to a RustRight documentation change. The executable fix belongs to RightKit. Run `python3 tools/history190/behavior/rightkit/run.py /path/to/rightkit`. On both machines, 0df3ea65 refused ignored target output, a807618a admitted it, and 63689591 still admitted it. Empty & tracked controls passed. The release module was retired, so the third observation is a historical reference. It earns no RustRight current credit.
