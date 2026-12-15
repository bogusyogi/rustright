// Keep the shipped child-process ledger and observe HTTP request starts. No
// credentials, URLs, request contents or response bodies are recorded here.
import {subscribe} from 'node:diagnostics_channel';
import {appendFileSync} from 'node:fs';
import path from 'node:path';
import {pathToFileURL} from 'node:url';
const {installSpawnLedger} = await import(pathToFileURL(path.join(process.env.SSOT_CONSUMER, 'spawn-ledger.mjs')));
if (!installSpawnLedger()) throw new Error('Production process ledger is unavailable');
for (const channel of ['undici:request:create', 'http.client.request.start']) {
  subscribe(channel, () => appendFileSync(process.env.RK_GATE_SPAWN_LEDGER,
    JSON.stringify({channel, pid: process.pid, at: Date.now()}) + '\n'));
}
