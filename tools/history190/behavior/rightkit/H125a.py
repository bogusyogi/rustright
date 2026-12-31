"""RightKit owns L304. Run in an archive of packages/release at the named revision."""
from pathlib import Path
import subprocess
import tempfile

script = """
import {collectPreflight} from "./packages/release/preflight.mjs";
const root=process.argv[1];
const checks=collectPreflight({
  platform:process.platform==="win32"?"win":"mac",
  appRoot:root, repoRoot:root, ownership:false,
  versionProbe:()=>"1", isBrokerManagedHost:()=>true,
  splitTargets:{mode:"split",boundTargets:[{prefix:"target",dir:root+"/external"}]}
});
const check=checks.find(c=>c.name==="split-target");
if (!check) throw Error("missing check");
console.log(check.status);
"""
with tempfile.TemporaryDirectory() as tmp:
    def git(*args):
        subprocess.run(['git','-C',tmp,*args],check=True)
    def preflight():
        return subprocess.check_output(['node','--input-type=module','-e',script,tmp],text=True).strip()
    root=Path(tmp)
    git('init','-q')
    (root/'.gitignore').write_text('/target/\n')
    clear=preflight()
    (root/'target').mkdir()
    (root/'target'/'app').write_text('local output')
    git('check-ignore','-q','target/app')
    ignored=preflight()
    git('add','-f','target')
    tracked=preflight()
    print('empty',clear,'ignored',ignored,'tracked',tracked)
    if clear!='ok' or tracked!='fail':
        raise RuntimeError('control failed')
    if ignored=='fail':
        print('H125a: ignored build output refused')
        raise SystemExit(1)
    if ignored!='ok':
        raise RuntimeError('unexpected preflight status')
