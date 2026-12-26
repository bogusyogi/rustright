// Tests for tools/release-resume.mjs (P234 resume and the create path, 26 December 2026). Run: node --test tools/release-resume.test.mjs
import assert from "node:assert/strict";
import { test } from "node:test";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { checksumsOf, resumeProblems, scratchProblems, tagCommitOf, tagProblems } from "./release-resume.mjs";

test("a checkout under the scratch folder is refused by name; a folder beside it is not (OD-21)", () => {
  const scratch = mkdtempSync(path.join(tmpdir(), "scratch-")); // a folder this test makes, so it runs on every machine
  try {
    const refused = scratchProblems({ root: path.join(scratch, "repo"), scratch });
    assert.equal(refused.length, 1);
    assert.match(refused[0], /lies under/);
    assert.deepEqual(scratchProblems({ root: `${scratch}-beside/repo`, scratch }), []);
  } finally {
    rmSync(scratch, { recursive: true, force: true });
  }
});

const SHA = "a".repeat(40);
const OTHER = "b".repeat(40);
const hex = (c) => c.repeat(64);
const WANTED = ["gate", "install.sh"];
const LOCAL = new Map([
  ["gate", { size: 10, sha256: hex("1") }],
  ["install.sh", { size: 4, sha256: hex("2") }],
]);
const resumable = () => ({
  tag: "v1.0.0",
  sha: SHA,
  tagName: "v1.0.0",
  tagCommit: SHA,
  targetCommitish: SHA,
  assets: [
    { name: "gate", size: 10, digest: `sha256:${hex("1")}` },
    { name: "install.sh", size: 4, digest: `sha256:${hex("2")}` },
  ],
  local: LOCAL,
  publishedSums: null,
  wanted: WANTED,
});
const refusedWith = (change, pattern) => {
  const problems = resumeProblems({ ...resumable(), ...change });
  assert.ok(problems.length > 0, "the release was resumed when it must be refused");
  assert.match(problems.join("\n"), pattern);
};
const withoutDigests = (extra = []) => ({
  assets: [{ name: "gate", size: 10 }, { name: "install.sh", size: 4 }, ...extra],
});

test("a release of this commit whose digests match may be resumed", () => {
  assert.deepEqual(resumeProblems(resumable()), []);
});

test("a tag that points to another commit refuses the resume", () => {
  refusedWith({ tagCommit: OTHER }, /v1\.0\.0 points to b+, not a+/);
});

test("a tag that is not on origin refuses the resume", () => {
  refusedWith({ tagCommit: null }, /is not on origin/);
});

test("a release named for another tag refuses the resume", () => {
  refusedWith({ tagName: "v0.9.0" }, /is named v0\.9\.0, not v1\.0\.0/);
});

test("a release made from another commit refuses the resume", () => {
  refusedWith({ targetCommitish: OTHER }, /was made from b+, not a+/);
});

test("a branch name as the release's target does not refuse on its own", () => {
  assert.deepEqual(resumeProblems({ ...resumable(), targetCommitish: "main" }), []);
});

test("a GitHub digest that differs from the local file refuses the resume", () => {
  refusedWith({ assets: [{ name: "gate", size: 10, digest: `sha256:${hex("9")}` }, resumable().assets[1]] }, /holds another gate/);
});

test("a file whose size differs refuses the resume", () => {
  refusedWith({ assets: [{ name: "gate", size: 99, digest: `sha256:${hex("1")}` }, resumable().assets[1]] }, /another gate \(its size differs\)/);
});

test("without a GitHub digest and without checksums.json the resume is refused with that reason", () => {
  refusedWith(withoutDigests(), /GitHub shows no digest for gate, and v1\.0\.0 has no checksums\.json to compare with/);
});

test("without a GitHub digest a matching checksums.json lets the resume go on", () => {
  const sums = new Map([["gate", hex("1")], ["install.sh", hex("2")]]);
  assert.deepEqual(resumeProblems({ ...resumable(), ...withoutDigests(), publishedSums: sums }), []);
});

test("checksums.json that disagrees with the local file refuses the resume", () => {
  const sums = new Map([["gate", hex("9")], ["install.sh", hex("2")]]);
  refusedWith({ ...withoutDigests(), publishedSums: sums }, /holds another gate: checksums\.json says otherwise/);
});

test("checksums.json that does not list a file refuses the resume", () => {
  const sums = new Map([["install.sh", hex("2")]]);
  refusedWith({ ...withoutDigests(), publishedSums: sums }, /checksums\.json does not list gate/);
});

test("a file GitHub holds that this run does not make refuses the resume", () => {
  refusedWith({ assets: [...resumable().assets, { name: "extra.bin", size: 1, digest: `sha256:${hex("3")}` }] }, /holds extra\.bin, which this run does not make/);
});

test("tagProblems refuses a tag that names another commit, and passes a tag that is absent or this commit", () => {
  assert.match(tagProblems({ tag: "v1.0.0", sha: SHA, tagCommit: OTHER }).join("\n"), /v1\.0\.0 points to b+, not a+/);
  assert.deepEqual(tagProblems({ tag: "v1.0.0", sha: SHA, tagCommit: null }), []);
  assert.deepEqual(tagProblems({ tag: "v1.0.0", sha: SHA, tagCommit: SHA }), []);
});

test("tagCommitOf takes the commit behind an annotated tag, not the tag object", () => {
  const text = `${OTHER}\trefs/tags/v1.0.0\n${SHA}\trefs/tags/v1.0.0^{}\n`;
  assert.equal(tagCommitOf(text, "v1.0.0"), SHA);
});

test("tagCommitOf takes the direct line of a lightweight tag and null when the tag is absent", () => {
  assert.equal(tagCommitOf(`${OTHER}\trefs/tags/v1.0.0\n`, "v1.0.0"), OTHER);
  assert.equal(tagCommitOf("", "v1.0.0"), null);
  assert.equal(tagCommitOf(`${OTHER}\trefs/tags/v0.9.0\n`, "v1.0.0"), null);
});

test("checksumsOf reads the assets object of checksums.json", () => {
  const sums = checksumsOf(JSON.stringify({ assets: { gate: hex("1"), "install.sh": hex("2") } }));
  assert.equal(sums.get("gate"), hex("1"));
  assert.equal(sums.get("install.sh"), hex("2"));
});

test("checksumsOf refuses a file without an assets object and an entry that is not a sha256 digest", () => {
  assert.throws(() => checksumsOf("{}"), /has no "assets" object/);
  assert.throws(() => checksumsOf('{"assets": []}'), /has no "assets" object/);
  assert.throws(() => checksumsOf(JSON.stringify({ assets: { gate: "sha256:" + hex("1") } })), /entry for gate is not a sha256 hex digest/);
});
