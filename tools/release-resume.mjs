// Decides whether an existing GitHub release may be resumed for the commit being released (P234, reviewed 26 December 2026).
// Pure: tools/release-local.mjs reads GitHub, origin and the local files, then passes what it read here. Every refusal is a
// sentence; an empty list means the release holds this commit's files and may be resumed.

import path from "node:path";

const HEX40 = /^[0-9a-f]{40}$/;
const HEX64 = /^[0-9a-f]{64}$/;

// `git ls-remote --tags origin refs/tags/<tag> refs/tags/<tag>^{}` prints "<sha>\t<ref>". For an annotated tag the line
// ending ^{} names the commit behind the tag, and that commit is the one that counts. Null when the tag is not on origin.
export function tagCommitOf(lsRemoteText, tag) {
  let direct = null;
  let peeled = null;
  for (const line of lsRemoteText.split("\n")) {
    const [sha, ref] = line.trim().split(/\s+/);
    if (ref === `refs/tags/${tag}`) direct = sha;
    if (ref === `refs/tags/${tag}^{}`) peeled = sha;
  }
  return peeled ?? direct ?? null;
}

// The refusal for a tag that already names another commit. Shared by the resume path and the create path (26 December 2026):
// a tag that is not on origin (null) is no refusal, since creating the release makes it.
export function tagProblems({ tag, sha, tagCommit }) {
  if (tagCommit === null || tagCommit === sha) return [];
  return [`${tag} points to ${tagCommit}, not ${sha}: that tag is another build; delete it on GitHub, then run this again`];
}

// checksums.json as release-local.mjs writes it: { "assets": { "<name>": "<sha256 hex>" } }. Returns a Map name -> hex.
export function checksumsOf(text) {
  const assets = JSON.parse(text)?.assets;
  if (!assets || typeof assets !== "object" || Array.isArray(assets)) throw new Error('checksums.json has no "assets" object');
  const sums = new Map();
  for (const [name, digest] of Object.entries(assets)) {
    if (typeof digest !== "string" || !HEX64.test(digest)) throw new Error(`checksums.json entry for ${name} is not a sha256 hex digest`);
    sums.set(name, digest);
  }
  return sums;
}

// tag: the tag this run releases; sha: the commit it releases; tagName, tagCommit (null when origin has no such tag),
// targetCommitish: what GitHub shows for the release; assets: GitHub's list ({ name, size, digest? }); local: Map of this
// run's files ({ size, sha256 }); publishedSums: Map from the checksums.json asset, or null when there is none; wanted: the
// names this run makes.
export function resumeProblems({ tag, sha, tagName, tagCommit, targetCommitish, assets, local, publishedSums, wanted }) {
  const problems = [];
  if (tagName !== tag) problems.push(`GitHub's release is named ${tagName}, not ${tag}`);
  if (tagCommit === null) problems.push(`${tag} is not on origin, so there is no commit to resume against`);
  else problems.push(...tagProblems({ tag, sha, tagCommit }));
  if (HEX40.test(targetCommitish ?? "") && targetCommitish !== sha) problems.push(`${tag} was made from ${targetCommitish}, not ${sha}`);

  const held = new Map(assets.map((asset) => [asset.name, asset]));
  for (const name of held.keys()) {
    if (!wanted.includes(name)) problems.push(`${tag} holds ${name}, which this run does not make: delete that release on GitHub, then run this again`);
  }
  for (const name of wanted.filter((n) => held.has(n))) {
    const theirs = held.get(name);
    const mine = local.get(name);
    if (!mine) {
      problems.push(`${name} is not among this run's files`);
    } else if (theirs.size !== mine.size) {
      problems.push(`${tag} holds another ${name} (its size differs): delete that release on GitHub, then run this again`);
    } else if (theirs.digest) {
      if (theirs.digest !== `sha256:${mine.sha256}`) problems.push(`${tag} holds another ${name}: delete that release on GitHub, then run this again`);
    } else if (publishedSums === null) {
      problems.push(`GitHub shows no digest for ${name}, and ${tag} has no checksums.json to compare with`);
    } else if (!publishedSums.has(name)) {
      problems.push(`GitHub shows no digest for ${name}, and checksums.json does not list ${name}`);
    } else if (publishedSums.get(name) !== mine.sha256) {
      problems.push(`${tag} holds another ${name}: checksums.json says otherwise`);
    }
  }
  return problems;
}

// OD-21 (26 December 2026): a release never runs in a checkout under the scratch folder. Pure: the caller hands in both folders, so the
// refusal is the same on every machine. A folder beside the scratch folder (its name only starts the same) is no refusal.
export function scratchProblems({ root, scratch }) {
  const inside = path.resolve(root).startsWith(`${path.resolve(scratch)}/`);
  return inside ? [`${root} lies under ${scratch}: builds run only in the repository's own folder (OD-21)`] : [];
}
