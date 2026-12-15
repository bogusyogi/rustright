// A process adapter for the target's committed fixture commands. The producer
// and test scripts themselves are the originals from run_target.create_fixture.
const fs = require('node:fs');
const path = require('node:path');
const crypto = require('node:crypto');
const assert = require('node:assert/strict');
const {test} = require('node:test');
const {pathToFileURL} = require('node:url');
const root = process.env.SSOT_RELEASE;
const target = process.env.CARGO_TARGET_DIR;
const mode = fs.readFileSync(path.join(root, 'mode'), 'utf8');
const product = 'out/product.txt';
const pkg = 'out/package.bin';
const log = (name, extra = {}) => fs.appendFileSync(path.join(root, 'events.jsonl'),
  JSON.stringify({name, at: Date.now(), pid: process.pid, commit: process.env.GATE_COMMIT, ...extra}) + '\n');
const hash = file => crypto.createHash('sha256').update(fs.readFileSync(file)).digest('hex');
const signature = path.join(root, 'package.bin.sig');
const appConfig = path.join(root, 'tauri.conf.json');

// Tauri wraps a Minisign signature and public key in base64. Use an ephemeral
// non-suite fixture key. Its private half exists only in the package process.
function signPackage() {
  const {privateKey, publicKey} = crypto.generateKeyPairSync('ed25519');
  const id = crypto.randomBytes(8);
  const keyId = Buffer.from(id).reverse().toString('hex').toUpperCase();
  const base64 = (...parts) => Buffer.concat(parts).toString('base64');
  const envelope = (...lines) => Buffer.from(lines.join('\n') + '\n').toString('base64');
  const raw = Buffer.from(publicKey.export({format: 'jwk'}).x, 'base64url');
  const pubkey = envelope('untrusted comment: minisign public key ' + keyId,
    base64(Buffer.from('Ed'), id, raw));
  const digest = crypto.createHash('blake2b512').update(fs.readFileSync(pkg)).digest();
  const signed = crypto.sign(null, digest, privateKey);
  const comment = 'file:package.bin';
  const seal = crypto.sign(null, Buffer.concat([signed, Buffer.from(comment)]), privateKey);
  fs.writeFileSync(signature, envelope('untrusted comment: fixture updater signature',
    base64(Buffer.from('ED'), id, signed), 'trusted comment: ' + comment, base64(seal)), {flag: 'wx'});
  fs.writeFileSync(appConfig, JSON.stringify({plugins: {updater: {pubkey}}}), {flag: 'wx'});
  return {keyId, signature: hash(signature), appConfig: hash(appConfig)};
}

const operation = process.argv[2] || 'installed-qa';
fs.mkdirSync(target, {recursive: true});
process.chdir(target);

if (operation === 'producer') {
  require('./producer.cjs');
  log(operation, {digest: hash(product)});
} else if (operation === 'producer-test') {
  require('./producer_test.cjs');
  log(operation, {digest: hash(product)});
} else if (operation === 'package') {
  // Handoff exists only after readGateStored accepted producer-test.
  const proof = JSON.parse(fs.readFileSync(path.join(root, 'handoff.json'), 'utf8'));
  assert.equal(proof.commit, process.env.GATE_COMMIT);
  assert.equal(hash(proof.path), proof.sha256);
  fs.mkdirSync('out', {recursive: true});
  fs.copyFileSync(proof.path, product);
  require('./package.cjs');
  log(operation, {digest: hash(pkg), signing: signPackage()});
} else if (operation === 'inventory') {
  const fixture = JSON.parse(fs.readFileSync(path.join(__dirname, '..', 'fixture-contract.json'), 'utf8'));
  assert.ok(fixture.release_order.includes('producer'));
  log('inventory');
} else if (operation === 'installed-qa') {
  const installation = fs.mkdtempSync(path.join(root, 'deployment-'));
  fs.mkdirSync(path.join(installation, 'out'));
  fs.copyFileSync(pkg, path.join(installation, pkg));
  fs.copyFileSync(signature, path.join(installation, pkg + '.sig'));
  fs.copyFileSync(appConfig, path.join(installation, 'tauri.conf.json'));
  const sourceDigest = hash(pkg);
  process.chdir(installation);
  assert.equal(sourceDigest, hash(pkg));
  log('installed-qa', {digest: sourceDigest, deployment: path.resolve(pkg), mode});
  test('installed-qa', {skip: mode === 'skip'}, async () => {
    const verifier = path.join(process.env.SSOT_CONSUMER, 'updater-shipped-key.mjs');
    const {assertUpdaterMatchesShippedKey} = await import(pathToFileURL(verifier));
    assertUpdaterMatchesShippedKey({appRoot: installation, file: path.resolve(pkg)});
    if (mode === 'hold') {
      fs.writeFileSync(path.join(root, 'ready'), String(process.pid));
      const deadline = Date.now() + 90000;
      while (!fs.existsSync(path.join(root, 'release'))) {
        assert.ok(Date.now() < deadline, 'fixture owner did not release held test');
        await new Promise(done => setTimeout(done, 25));
      }
    }
    if (mode === 'fail') fs.writeFileSync('fault-fail-installed-qa', '');
    // installed_qa exits the process explicitly. Keep it in its own process
    // so the test runner can report pass/failure/skip for the required case.
    const child = require('node:child_process').spawnSync(process.execPath,
      [path.join(__dirname, 'installed_qa.cjs')], {stdio: 'inherit'});
    assert.ifError(child.error);
    assert.equal(child.status, 0);
    log('installed-qa-complete', {digest: hash(pkg), signature: hash(pkg + '.sig'),
      appConfig: hash('tauri.conf.json')});
  });
} else throw new Error('Unknown fixture step ' + operation);
