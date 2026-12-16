#!/usr/bin/env python3
"""Black-box target-contract journeys for the consolidated public gate.

The coordinator binds gate-standard, the selected gate and the paired RightKit
release adapter. Missing operations are blocked. No publication is requested.
"""
from __future__ import annotations

import argparse
import copy
import datetime as dt
import hashlib
import json
import os
from pathlib import Path
import platform
import re
import shutil
import subprocess
import sys
import time
import uuid

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tools"))
from packlib import digest, suite_digest, SCHEMA

# Current owner scope: only Cargo, Go and Node are delivery requirements.
# Swift/Gradle/CMake/Python/custom are deferred and cannot block this suite.
ADAPTERS = ("cargo", "go", "node")
MANIFESTS = {"cargo":"rust/Cargo.toml", "go":"go/go.mod", "node":"web/package.json"}
ROOTS = {k: str(Path(v).parent).replace('\\','/') for k,v in MANIFESTS.items()}

PLAN_RULES = [
 ("cycle", "B02", "PLAN_CYCLE", "A directed cycle is refused", ["L207","S7.4-4"]),
 ("dangling-prerequisite", "B02", "MISSING_PREREQUISITE", "A missing prerequisite is refused", ["L207","L207"]),
 ("output-collision", "C06", "OUTPUT_COLLISION", "Two producers cannot own one final output", ["L127","L176"]),
 ("build-deploy-effect", "B06", "EFFECT_NOT_ALLOWED", "Ordinary build cannot deploy", []),
 ("missing-required-outcome", "G02", "MISSING_REQUIRED_OUTCOME", "Products retain required output-free tests", ["L45","L188"]),
 ("unknown-input", "C04", "INPUT_UNRESOLVED", "Unresolved declared input is refused", ["L138","L157"]),
 ("escaping-output", "C06", "OUTPUT_ESCAPE", "A final output cannot escape its owned root", ["L165","L194"]),
 ("wrong-source", "D01", "SOURCE_MISMATCH", "A plan belongs to the selected commit/tree", ["L53","L168"]),
 ("foreign-private-target", "B06", "TARGET_OWNERSHIP", "An app cannot choose the shared/private Cargo directories", ["L128","L189"]),
 ("missing-standard", "C01", "STANDARD_REQUIRED", "The mandatory standard cannot disappear", ["L154","L190"]),
]
WORKFLOW_RULES = [
 ("deterministic", "B02", "WORKFLOW_DRIFT", "Regeneration is byte-for-byte deterministic", ["L207"]),
 ("exact-engine-pin", "B01", "ENGINE_PIN_MISMATCH", "Reusable workflow pins the exact engine source", ["L35","L205"]),
 ("dispatch-only", "I01", "AUTOMATIC_TRIGGER", "Workflow starts only by explicit dispatch", ["L182","L198"]),
 ("read-permissions", "I01", "PERMISSIONS_TOO_BROAD", "Generated caller uses the agreed read permission", []),
 ("source-binding", "I02", "SOURCE_BINDING_MISSING", "Source and request binding survive workflow generation", ["L174","L191"]),
 ("app-check-preserved", "B02", "REQUIRED_ACTION_MISSING", "Product-specific required work remains selected", ["L207"]),
]
RELEASE_RULES = [
 ("output-free-failure", "H02", "REQUIRED_OUTCOME_FAILED", "Failed output-free QA blocks publication", ["L188","L201"]),
 ("missing-outcome", "H02", "REQUIRED_OUTCOME_MISSING", "Missing required QA blocks publication", ["L188"]),
 ("cancelled-outcome", "H02", "REQUIRED_OUTCOME_CANCELLED", "Cancelled required QA blocks publication", ["L98","L188"]),
 ("pending-outcome", "H02", "REQUIRED_OUTCOME_PENDING", "Running required QA blocks publication", ["L113","L188"]),
 ("skipped-outcome", "H02", "REQUIRED_OUTCOME_SKIPPED", "Skipped required QA cannot qualify the product", ["L48","L188"]),
 ("identity-swap", "H02", "REQUIRED_OUTCOME_MISSING", "Equal-count outcome substitution is refused", ["LR19N-2"]),
 ("same-size-tamper", "H03", "ARTIFACT_DIGEST_MISMATCH", "Tampered artifact is refused without rebuilding", ["L176","L208"]),
 ("unsupported-provider", "H05", "PROVIDER_UNSUPPORTED", "An unsupported release provider is refused", ["L46"]),
]


def case_definitions():
    """Specific implemented assertions, intentionally separate from group cases."""
    specs=[]
    for adapter in ADAPTERS:
        specs.append(("PLAN-discover-"+adapter,"B03","T1","journey_plan",
                      "Discover the real "+adapter+" native root without conflating it with another workspace",
                      "Change only that product's root to a nonexistent directory and validate the supplied plan.",
                      "ROOT_UNRESOLVED",["L159","L171","L178","L180"]))
    for name,gid,code,title,rids in PLAN_RULES:
        specs.append(("PLAN-"+name,gid,"T1","journey_plan",title,
                      "Apply exactly the named single graph mutation to the previously accepted plan.",code,rids))
    for name,gid,code,title,rids in WORKFLOW_RULES:
        specs.append(("WORKFLOW-"+name,gid,"T8","journey_workflow",title,
                      "Change only the named field in the actual generated workflow, then run the gate's workflow verification.",code,rids))
    specs.append(("NATIVE-caller","B02","T8","journey_native",
                  "Commit the generated caller, build all three native workspaces and verify the tests and products",
                  "Remove just the Node outcome from the reusable job's actual input and rerun admission.",
                  "REQUIRED_ACTION_MISSING",["L159","L178","L207"]))
    for name,gid,code,title,rids in RELEASE_RULES:
        specs.append(("RELEASE-"+name,gid,"T9","journey_release",title,
                      "Exercise the named fault through authentic producer/package/test execution or exact artifact tamper; never manufacture passing gate evidence.",code,rids))
    result=[]
    for ident,gid,family,function,title,negative,code,rids in specs:
        for polarity in ("positive","negative"):
            cid="TARGET-"+ident+("-P" if polarity=="positive" else "-N")
            result.append({"id":cid,"group_id":gid,"family_id":family,"polarity":polarity,
              "title":title+(" — valid control" if polarity=="positive" else " — single fault"),
              "setup":"One committed fixture and accepted baseline are reused for this journey's dependent phases.",
              "action":("Run the real configured gate operation against the valid independent fixture." if polarity=="positive" else negative),
              "expected":("Observe the specifically asserted valid graph, workflow or final release result." if polarity=="positive" else "Nonzero refusal with the configured specific "+code+" cause; unrelated errors do not pass."),
              "oracle":"Independently authored fixture roots/edges/outcomes plus actual generated files, subprocess outputs and artifact SHA-256s. See target/README.md for scope.",
              "expected_refusal":code if polarity=="negative" else None,
              "platforms":["windows","macos","linux"],"execution_kind":"target-contract-journey",
              "record_ids":sorted(set(rids)),"implementation":{"status":"implemented","file":"target/run_target.py","function":function,"test_ids":[cid],"binding_scope":"Concrete partial assertion; does not qualify the entire parent group or native products."},
              "paired_case_id":"TARGET-"+ident+("-N" if polarity=="positive" else "-P"),
              "evidence_status":"not_run","runtime_qualification":False})
    return result


class Blocked(Exception): pass
class Failure(Exception): pass


def now(): return dt.datetime.now(dt.timezone.utc).isoformat()
def write_json(path, data):
    path=Path(path);path.parent.mkdir(parents=True,exist_ok=True)
    path.write_text(json.dumps(data,ensure_ascii=False,indent=2)+"\n",encoding="utf-8")
def require(condition,message):
    if not condition: raise Failure(message)
def pointer(obj,path):
    if not path: return obj
    for token in path.strip('/').split('/'):
        token=token.replace('~1','/').replace('~0','~')
        obj=obj[int(token)] if isinstance(obj,list) else obj[token]
    return obj


def create_fixture(path):
    path.mkdir(parents=True,exist_ok=True)
    files={
      "rust/Cargo.toml":'[package]\nname="gate-fixture-rust"\nversion="0.1.0"\nedition="2021"\n[workspace]\n',
      "rust/Cargo.lock":'version = 3\n[[package]]\nname = "gate-fixture-rust"\nversion = "0.1.0"\n',
      "rust/src/main.rs":'fn main() { println!("rust-fixture-v1"); }\n',
      "go/go.mod":'module acceptance.invalid/go-fixture\n\ngo 1.21\n',
      "go/main.go":'package main\nimport "fmt"\nfunc main() { fmt.Println("go-fixture-v1") }\n',
      "go/main_test.go":'package main\nimport "testing"\nfunc TestRequiredObservation(t *testing.T) { t.Log("go-required-observation") }\n',
      "web/package.json":json.dumps({"name":"gate-fixture-web","version":"1.0.0","private":True,"scripts":{"build":"node build.cjs","test":"node test.cjs"}})+"\n",
      "web/package-lock.json":json.dumps({"name":"gate-fixture-web","version":"1.0.0","lockfileVersion":3,"requires":True,"packages":{"":{"name":"gate-fixture-web","version":"1.0.0"}}})+"\n",
      "web/build.cjs":"require('fs').mkdirSync('out',{recursive:true});require('fs').writeFileSync('out/web.txt','web-fixture-v1\\n');\n",
      "web/test.cjs":"if(!require('fs').readFileSync('out/web.txt','utf8').includes('web-fixture-v1'))process.exit(1);console.log('web-required-observation');\n",
      "assets/embedded.txt":"embedded-v1\n",
      "release/producer.cjs":'const fs=require("fs");fs.mkdirSync("out",{recursive:true});fs.writeFileSync("out/product.txt","gate-acceptance-product-v1\\n");\n',
      "release/package.cjs":'const fs=require("fs");fs.mkdirSync("out",{recursive:true});fs.writeFileSync("out/package.bin",Buffer.concat([Buffer.from("PACKAGE\\n"),fs.readFileSync("out/product.txt")]));\n',
      "release/installed_qa.cjs":'const fs=require("fs");require("assert").strictEqual(fs.readFileSync("out/package.bin","utf8"),"PACKAGE\\ngate-acceptance-product-v1\\n");console.log("required-installed-package-observation");process.exit(fs.existsSync("fault-fail-installed-qa")?1:0);\n',
      "release/producer_test.cjs":'require("assert").strictEqual(require("fs").readFileSync("out/product.txt","utf8"),"gate-acceptance-product-v1\\n");console.log("required-producer-observation");\n',
    }
    declaration=['schema = "rustright.target-fixture/1"','classification = "product"','standard = "candidate-pinned"','']
    for adapter in ADAPTERS:
        declaration += ['[[products]]','id = "product-'+adapter+'"','adapter = "'+adapter+'"',
          'root = "'+ROOTS[adapter]+'"','manifest = "'+MANIFESTS[adapter]+'"',
          'required_outcomes = ["test-'+adapter+'"]','expected_outputs = ["out/'+adapter+'/product"]','']
        declaration += ['[[tests]]','id = "test-'+adapter+'"','adapter = "'+adapter+'"','root = "'+ROOTS[adapter]+'"',
          'prerequisites = ["product-'+adapter+'"]','expected_outputs = []','effect_class = "test"','required = true','']
    declaration += ['[release]','adapter = "node"','producer = "release/producer.cjs"','producer_test = "release/producer_test.cjs"',
                    'package = "release/package.cjs"','installed_qa = "release/installed_qa.cjs"','publication_provider = "dry-run"','']
    files['fixture-declaration.toml']='\n'.join(declaration)
    expected={"schema":"rustright.target-fixture/1","adapters":list(ADAPTERS),"manifests":MANIFESTS,
              "roots":ROOTS,"required_product_ids":["product-"+a for a in ADAPTERS],
              "required_output_free_test_ids":["test-"+a for a in ADAPTERS],
              "protected_source_inputs":["assets/embedded.txt"],
              "release_order":["producer","producer-test","packaging-admission","package","installed-qa","publication-admission"],
              "real_native_products_qualified_by_this_plan_test":False}
    files['fixture-contract.json']=json.dumps(expected,indent=2)+"\n"
    for name,content in files.items():
        f=path/name;f.parent.mkdir(parents=True,exist_ok=True);f.write_text(content,encoding='utf-8')
    for argv in (['git','init','-q'],['git','config','user.name','Gate Acceptance'],['git','config','user.email','gate-acceptance@invalid.example'],['git','config','commit.gpgsign','false'],['git','add','.'],['git','commit','-qm','Acceptance fixture']):
        r=subprocess.run(argv,cwd=path,stdout=subprocess.PIPE,stderr=subprocess.PIPE,text=True,timeout=30)
        if r.returncode: raise Blocked('Git fixture creation failed: '+r.stderr.strip())
    def git(arg): return subprocess.check_output(['git','rev-parse',arg],cwd=path,text=True,timeout=10).strip()
    return {"repo":str(path),"commit":git('HEAD'),"tree":git('HEAD^{tree}'),"fixture":str(path/'fixture-contract.json')}


class Runner:
    def __init__(self,args):
        self.args=args;self.out=Path(args.out).resolve();self.out.mkdir(parents=True,exist_ok=True)
        self.commands=[];self.results=[];self.count=0;self.start=now();self.run_id=str(uuid.uuid4())
        self.binding=None;self.binding_error='No target binding supplied; the consolidated operations are not assumed to exist.'
        if args.binding:
            try:
                self.binding=json.loads(Path(args.binding).read_text(encoding='utf-8'))
                require(self.binding.get('schema')=='rustright.target-binding/1','Unknown target binding schema')
                require(self.binding.get('status')=='bound','Binding must explicitly be reviewed as bound; the example is a template')
                self.binding_error=''
            except (OSError,ValueError,Failure) as exc:self.binding_error=str(exc);self.binding=None
        self.context={'gate':str(Path(args.gate).resolve()),'engine_sha':args.engine_sha or '',
                      'out':str(self.out),'python':sys.executable}
        self.fixture=None;self.plan=None;self.plan_failure=None;self.plan_path=self.out/'work'/'accepted-plan.json'
        self.catalogue={c['id']:c for c in case_definitions()}

    def operation(self,name,extra=None,expected_code=None):
        if self.binding is None: raise Blocked(self.binding_error)
        template=self.binding.get('commands',{}).get(name)
        if not isinstance(template,list) or not template or not all(isinstance(x,str) for x in template):
            raise Blocked('No real command binding for '+name)
        ctx=dict(self.context);ctx.update(extra or {})
        try: argv=[x.format_map(ctx) for x in template]
        except KeyError as exc: raise Blocked('Binding uses unknown placeholder '+str(exc))
        self.count+=1;stem=f'commands/{self.count:03d}-{name}'
        t0=time.monotonic(); started=now()
        env=os.environ.copy();env['GATE_ACCEPTANCE_NO_SEND']='1';env['GATE_ACCEPTANCE_RUN_ID']=self.run_id
        try:
            p=subprocess.run(argv,cwd=ctx.get('repo',self.out),env=env,capture_output=True,text=True,
                             timeout=min(int(self.binding.get('timeout_seconds',60)),300),shell=False)
        except (OSError,subprocess.TimeoutExpired) as exc:
            write_json(self.out/(stem+'.json'),{'argv':argv,'error':str(exc),'started_at':started})
            raise Failure('Actual operation could not complete: '+str(exc))
        log={'argv':argv,'cwd':ctx.get('repo',str(self.out)),'exit_code':p.returncode,
             'stdout':p.stdout,'stderr':p.stderr,'started_at':started,'duration_seconds':time.monotonic()-t0}
        write_json(self.out/(stem+'.json'),log);self.commands.append(stem+'.json')
        try: payload=json.loads(p.stdout)
        except json.JSONDecodeError as exc: raise Failure('Configured real command did not return its bound JSON contract: '+str(exc))
        for key in ('plan','workflow','scenario'):
            if key in ctx and Path(ctx[key]).is_file():
                self.commands.append(Path(ctx[key]).relative_to(self.out).as_posix())
        if expected_code:
            actual_code=self.binding.get('error_codes',{}).get(expected_code,expected_code)
            errors=payload.get('errors',[])
            require(p.returncode!=0,'Negative input was accepted with exit zero')
            require(isinstance(errors,list),'Expected an errors array from the actual refusal')
            codes=[e.get('code') for e in errors if isinstance(e,dict)]
            require(actual_code in codes,'Wrong-cause refusal: expected '+actual_code+', observed '+repr(codes))
            require(payload.get('work_started') is False,'Invalid plan/workflow started downstream work')
        else:
            require(p.returncode==0,'Valid control refused: '+p.stderr.strip()+' '+p.stdout[:400])
            require(payload.get('ok',True) is not False,'Valid control has ok=false')
        return payload,stem+'.json'

    def result(self,cid,fn):
        before=len(self.commands);start=time.monotonic();meta=self.catalogue[cid]
        try:
            observation=fn();status='pass'
            require(bool(observation),'Assertion returned no observable result')
        except Blocked as exc:status='blocked';observation=str(exc)
        except (Failure,KeyError,TypeError,ValueError,OSError,subprocess.CalledProcessError) as exc:status='fail';observation=str(exc)
        evidence=list(dict.fromkeys(self.commands[before:]))
        if not evidence:
            note='assertions/'+cid+'.json';write_json(self.out/note,{'case_id':cid,'status':status,'observed':observation});evidence=[note]
        self.results.append({'case_id':cid,'polarity':meta['polarity'],'status':status,'observed':observation,
            'evidence':evidence,'duration_seconds':time.monotonic()-start,'gate_mocked':False,
            'scope':'target-contract','native_product_qualification':False})

    def fixture_ready(self, release=False):
        if self.binding is None: raise Blocked(self.binding_error)
        separate=not release and 'prepare_plan_fixture' in self.binding.get('commands',{})
        folder='plan' if separate else 'fixture'
        prepare='prepare_plan_fixture' if separate else 'prepare_fixture'
        if self.fixture is None or Path(self.fixture['repo']).name != folder:
            self.fixture=create_fixture(self.out/'work'/folder);self.context.update(self.fixture)
            # Optional source-only syntax translation for a real gate's agreed
            # declaration grammar. It may not replace products/tests or results.
            if prepare in self.binding.get('commands',{}):
                self.operation(prepare)
                p=subprocess.run(['git','status','--porcelain'],cwd=self.context['repo'],capture_output=True,text=True,timeout=10)
                if p.stdout:
                    for argv in (['git','add','.'],['git','commit','-qm','Bind fixture declaration syntax']):
                        subprocess.run(argv,cwd=self.context['repo'],check=True,stdout=subprocess.PIPE,stderr=subprocess.PIPE,timeout=30)
                    self.context['commit']=subprocess.check_output(['git','rev-parse','HEAD'],cwd=self.context['repo'],text=True).strip()
                    self.context['tree']=subprocess.check_output(['git','rev-parse','HEAD^{tree}'],cwd=self.context['repo'],text=True).strip()
        return self.context

    def baseline_plan(self):
        if self.plan_failure:
            raise Blocked('The valid plan prerequisite already failed; dependent controls did not run: '+self.plan_failure)
        try:
            return self._baseline_plan()
        except (Failure,KeyError,TypeError,ValueError,OSError) as exc:
            self.plan_failure=str(exc);self.plan=None
            raise

    def _baseline_plan(self):
        self.fixture_ready()
        if self.plan is None:
            raw,log=self.operation('discover')
            plan=pointer(raw,self.binding.get('response_paths',{}).get('plan','/plan'))
            require(isinstance(plan,dict),'No typed plan object')
            require(plan.get('source',{}).get('commit')==self.context['commit'],'Plan commit differs from selected source')
            require(plan.get('source',{}).get('tree')==self.context['tree'],'Plan tree differs from selected source')
            require(plan.get('standard'),'Plan omits the mandatory pinned standard')
            if 'prepare_plan_fixture' in self.binding['commands']:
                checker=self.binding['commands']['discover'][0]
                require(plan['standard']==dict(identity=digest(checker), revision=self.context['engine_sha']),
                        "Checker identity does not match the selected standard and engine")
                require('assets/embedded.txt' in node(plan,'product-cargo')['input_closure'],
                        "Declared embedded input missing from Cargo closure")
            require(isinstance(plan.get('nodes'),list),'Plan nodes must be a list')
            ids=[n.get('id') for n in plan['nodes']]
            require(len(ids)==len(set(ids)),'Plan contains duplicate node IDs')
            check_independent_graph(plan)
            for a in ADAPTERS:
                p=node(plan,'product-'+a);t=node(plan,'test-'+a)
                require(p.get('adapter')==a,'Wrong adapter for '+a)
                require(p.get('root')==ROOTS[a],'Native root flattened or moved: '+a)
                require('test-'+a in p.get('required_outcomes',[]),'Required test omitted for '+a)
                require('product-'+a in t.get('prerequisites',[]),'Producer-to-test edge omitted for '+a)
                require(t.get('expected_outputs')==[],'Output-free test invented a file output: '+a)
                require(p.get('expected_outputs'),'Product has no expected output: '+a)
                require(MANIFESTS[a] in p.get('input_closure',[]),'Native manifest omitted from input closure: '+a)
            write_json(self.plan_path,plan);self.plan_log=log
            valid,validation_log=self.operation('validate_plan',{'plan':str(self.plan_path)})
            require(valid.get('valid',True) is True,'Baseline typed plan was not admitted')
            self.plan=plan
            self.plan_validation_log=validation_log
        return self.plan

    def positive_plan(self,adapter=None):
        p=self.baseline_plan()
        self.commands.extend([self.plan_log,self.plan_validation_log,'work/accepted-plan.json'])
        if adapter:
            prod=node(p,'product-'+adapter);test=node(p,'test-'+adapter)
            return {'adapter':adapter,'root':prod['root'],'manifest':MANIFESTS[adapter],
                    'product_id':prod['id'],'required_test_id':test['id'],'output_free':test['expected_outputs']==[],
                    'source':p['source'],'scope':'Static discovery and typed-plan semantics; no native product compile claimed.'}
        return {'valid_plan':str(self.plan_path.relative_to(self.out)),'source':p['source'],'nodes':len(p['nodes'])}

    def negative_plan(self,name,code,adapter=None):
        p=copy.deepcopy(self.baseline_plan())
        if adapter:node(p,'product-'+adapter)['root']='absent-'+adapter
        elif name=='cycle':node(p,'product-cargo').setdefault('prerequisites',[]).append('test-cargo')
        elif name=='dangling-prerequisite':node(p,'product-cargo').setdefault('prerequisites',[]).append('no-such-node')
        elif name=='output-collision':node(p,'product-go')['expected_outputs']=copy.deepcopy(node(p,'product-cargo')['expected_outputs'])
        elif name=='build-deploy-effect':node(p,'product-node')['effect_class']='deploy'
        elif name=='missing-required-outcome':node(p,'product-go')['required_outcomes']=[]
        elif name=='unknown-input':node(p,'product-cargo').setdefault('input_closure',[]).append('missing/required-input.txt')
        elif name=='escaping-output':node(p,'product-node')['expected_outputs']=['../outside-owned-root.bin']
        elif name=='wrong-source':p['source']['commit']='0'*40
        elif name=='foreign-private-target':node(p,'product-cargo').setdefault('env',{})['CARGO_TARGET_DIR']='app-chosen-target'
        elif name=='missing-standard':p.pop('standard',None)
        else: raise Failure('Unknown plan mutation '+name)
        path=self.out/'work'/('fault-plan-'+name+'.json');write_json(path,p)
        result,log=self.operation('validate_plan',{'plan':str(path)},expected_code=code)
        return {'single_mutation':name,'specific_errors':result['errors'],'source_plan_digest':digest(self.plan_path),'fault_plan_digest':digest(path)}

    def finish(self):
        expected={c['id'] for c in case_definitions()};seen={r['case_id'] for r in self.results}
        for cid in sorted(expected-seen):
            self.result(cid,lambda: (_ for _ in ()).throw(Blocked('Journey prerequisite did not reach this case')))
        counts={s:sum(r['status']==s for r in self.results) for s in ('pass','fail','blocked','not_run')}
        report={'schema':SCHEMA,'run_id':self.run_id,'started_at':self.start,'finished_at':now(),
            'suite_digest':suite_digest(ROOT),'candidate':{'binary_sha256':digest(self.args.gate),
                'binary_path':str(Path(self.args.gate).resolve()),'commit':self.args.engine_sha or None},
            'platform':{'os':{'Darwin':'macos','Windows':'windows'}.get(platform.system(),platform.system().lower()),'arch':platform.machine()},
            'binding_sha256':digest(self.args.binding) if self.args.binding else None,
            'counts':counts,'full_qualification':False,'scope':'Local plan, workflow, optional native replay and release admission. Hosted dispatch and installed applications require separate evidence.',
            'results':self.results}
        write_json(self.out/'results.json',report)
        print(json.dumps({'results':str(self.out/'results.json'),'counts':counts,'full_qualification':False}))
        return 1 if counts['fail'] or counts['blocked'] else 0


def node(plan,ident):
    found=[n for n in plan['nodes'] if n.get('id')==ident]
    require(len(found)==1,'Expected exactly one independently declared node '+ident)
    return found[0]


def check_independent_graph(plan):
    """Independent fixture oracle; the gate's own valid flag is insufficient."""
    nodes={n['id']:n for n in plan['nodes']};active=set();done=set();outputs={}
    def visit(ident):
        require(ident in nodes,'Baseline has a dangling prerequisite '+str(ident))
        require(ident not in active,'Baseline graph already contains a cycle')
        if ident in done:return
        active.add(ident)
        for parent in nodes[ident].get('prerequisites',[]):visit(parent)
        active.remove(ident);done.add(ident)
    for ident,n in nodes.items():
        visit(ident)
        for output in n.get('expected_outputs',[]):
            require(isinstance(output,str) and output and not Path(output).is_absolute(),'Baseline output is not an owned relative path')
            require('..' not in Path(output).parts,'Baseline output escapes its root')
            require(output not in outputs,'Baseline output already has two owners')
            outputs[output]=ident
        for outcome in n.get('required_outcomes',[]):
            require(outcome in nodes,'Baseline names an absent required outcome')
        if ident.startswith('product-'):
            require(n.get('effect_class') in ('build','compile','produce'),'Baseline product has non-build effects')
        if ident.startswith('test-'):
            require(n.get('effect_class') in ('test','qa'),'Baseline test has non-test effects')


def journey_plan(r):
    """One source/plan baseline; independent single-fault graph transitions."""
    for adapter in ADAPTERS:
        r.result('TARGET-PLAN-discover-'+adapter+'-P',lambda a=adapter:r.positive_plan(a))
        r.result('TARGET-PLAN-discover-'+adapter+'-N',lambda a=adapter:r.negative_plan('discover-'+a,'ROOT_UNRESOLVED',a))
    for name,gid,code,title,rids in PLAN_RULES:
        r.result('TARGET-PLAN-'+name+'-P',r.positive_plan)
        r.result('TARGET-PLAN-'+name+'-N',lambda n=name,c=code:r.negative_plan(n,c))


def yaml_module():
    try: import yaml
    except ImportError: raise Blocked('Workflow byte inspection requires PyYAML. Install target/requirements.txt; JSON/model-only checking is not accepted.')
    class Loader(yaml.SafeLoader):pass
    # YAML 1.1 interprets `on` as boolean. Remove its implicit bool resolver so
    # GitHub Actions keys are read literally; values used here are explicit.
    Loader.yaml_implicit_resolvers={k:[(t,rx) for t,rx in v if t!='tag:yaml.org,2002:bool'] for k,v in Loader.yaml_implicit_resolvers.items()}
    return yaml,Loader


def workflow_data(path):
    yaml,Loader=yaml_module()
    data=yaml.load(Path(path).read_text(encoding='utf-8'),Loader=Loader)
    require(isinstance(data,dict),'Generated workflow is not a mapping')
    return data


def workflow_invariants(r,path):
    data=workflow_data(path);trigger=data.get('on')
    events=set(trigger) if isinstance(trigger,(dict,list)) else {trigger}
    require(events=={'workflow_dispatch'},'Workflow has non-dispatch activation: '+repr(events))
    require(data.get('permissions')=={'contents':'read'},'Caller permission contract differs')
    jobs=data.get('jobs');require(isinstance(jobs,dict) and jobs,'No actual jobs')
    calls=[j for j in jobs.values() if isinstance(j,dict) and 'uses' in j]
    require(len(calls)==1,'Expected one canonical reusable-workflow call')
    job=calls[0];pin='bogusyogi/rustright/.github/workflows/gate-reusable.yml@'+r.context['engine_sha']
    require(job.get('uses')==pin,'Reusable workflow must name exact selected engine commit')
    arguments=job.get('with',{})
    for key in ('expected_sha','expected_tree','request_id'):
        require(arguments.get(key)=='${{ inputs.'+key+' }}','Wrong source/request forwarding for '+key)
    inputs=trigger.get('workflow_dispatch',{}).get('inputs',{}) if isinstance(trigger,dict) else {}
    for key in ('expected_sha','expected_tree','request_id'):
        declaration=inputs.get(key,{})
        require(declaration.get('type')=='string' and declaration.get('required') in (True,'true'),'Required dispatch input declaration missing: '+key)
    selected=arguments.get('required_outcomes')
    if isinstance(selected,str):
        try:selected=json.loads(selected)
        except ValueError:selected=[x.strip() for x in selected.split(',') if x.strip()]
    require(isinstance(selected,list) and all('test-'+a in selected for a in ADAPTERS),'Generated caller drops an app required outcome')
    return data


def journey_workflow(r):
    """Render once/twice, then tamper one actual workflow field per refusal."""
    state={}
    def baseline():
        if state.get('failure'):raise Blocked('Valid workflow prerequisite failed: '+state['failure'])
        r.baseline_plan()
        if not re.fullmatch('[0-9a-f]{40}',r.context.get('engine_sha','')):
            raise Blocked('A real selected 40-character engine commit is required for workflow source binding')
        if 'path' not in state:
            first=r.out/'work'/'ci-first.yml';second=r.out/'work'/'ci-second.yml'
            _,l1=r.operation('generate_workflow',{'plan':str(r.plan_path),'workflow':str(first)})
            _,l2=r.operation('generate_workflow',{'plan':str(r.plan_path),'workflow':str(second)})
            require(first.is_file() and second.is_file(),'Generator did not create the requested real files')
            require(first.read_bytes()==second.read_bytes(),'Second generation changed bytes')
            try:data=workflow_invariants(r,first)
            except (Failure,KeyError,TypeError,ValueError,OSError) as exc:
                state['failure']=str(exc);raise
            _,l3=r.operation('verify_workflow',{'plan':str(r.plan_path),'workflow':str(first)})
            state.update(path=first,data=data,logs=[l1,l2,l3])
        r.commands.extend([*state['logs'],'work/accepted-plan.json','work/ci-first.yml','work/ci-second.yml'])
        return {'workflow_sha256':digest(state['path']),'actual_file':str(state['path'].relative_to(r.out)),
                'source_commit':r.context['commit'],'engine_commit':r.context['engine_sha'],'all_required_outcomes_preserved':True}
    def negative(name,code):
        baseline();data=copy.deepcopy(state['data']);jobs=data['jobs'];job=next(j for j in jobs.values() if isinstance(j,dict) and 'uses' in j)
        if name=='deterministic': data['name']='unexpected-generated-name-drift'
        elif name=='exact-engine-pin':job['uses']=job['uses'].split('@')[0]+'@'+'0'*40
        elif name=='dispatch-only':
            if isinstance(data['on'],dict):data['on']['push']={}
            else:data['on']={'workflow_dispatch':{},'push':{}}
        elif name=='read-permissions':data['permissions']['contents']='write'
        elif name=='source-binding':job['with'].pop('expected_tree')
        elif name=='app-check-preserved':
            vals=job['with']['required_outcomes'];vals=json.loads(vals) if isinstance(vals,str) and vals.lstrip().startswith('[') else vals.split(',') if isinstance(vals,str) else vals
            job['with']['required_outcomes']=json.dumps([x for x in vals if x!='test-node'])
        else:raise Failure('Unknown workflow mutation')
        if name=='dispatch-only' and not isinstance(data['on'],dict):data['on']={'workflow_dispatch':{},'push':{}}
        path=r.out/'work'/('fault-workflow-'+name+'.yml')
        # JSON is a YAML subset and removes quoting ambiguities in the one-field mutation.
        write_json(path,data)
        result,log=r.operation('verify_workflow',{'plan':str(r.plan_path),'workflow':str(path)},expected_code=code)
        return {'single_mutation':name,'specific_errors':result['errors'],'fault_workflow_sha256':digest(path)}
    for name,gid,code,title,rids in WORKFLOW_RULES:
        r.result('TARGET-WORKFLOW-'+name+'-P',baseline)
        r.result('TARGET-WORKFLOW-'+name+'-N',lambda n=name,c=code:negative(n,c))


def journey_native(r):
    from native_plan import exercise
    state={}
    def baseline():
        if not r.args.native:
            raise Blocked("Native generated caller replay requires --native")
        if not (r.out/'work'/'ci-first.yml').is_file():
            raise Blocked("No generated caller to execute")
        state.update(exercise(r,require,digest,write_json,workflow_data))
        return state
    def dropped():
        if not state:
            raise Blocked("No passing caller to perturb")
        names=list(state['required_outcomes'])
        names.remove("test-node")
        reply,_=r.operation('check_outcomes',dict(state['source'],outcomes=json.dumps(names)),
                            expected_code='REQUIRED_ACTION_MISSING')
        return dict(source=state['source'],selected=names,errors=reply['errors'])
    r.result('TARGET-NATIVE-caller-P',baseline)
    r.result('TARGET-NATIVE-caller-N',dropped)


def journey_release(r):
    """Exercise authentic stored outcomes through a configured release driver.

    The binding operation must execute the actual gate and downstream dry-run
    consumer. It cannot substitute a fabricated stored reply or verifier-only
    replay. Its original command log files are retained and hashed here.
    """
    baseline_state={}
    def scenario(name,negative=False,code=None):
        r.fixture_ready(release=True)
        request=r.out/'work'/('release-scenario-'+name+'.json')
        write_json(request,{'schema':'rustright.release-acceptance-scenario/1','scenario':name,
          'repo':r.context['repo'],'commit':r.context['commit'],'tree':r.context['tree'],
          'gate':r.context['gate'],'out':str(r.out/'release'/name),'send':False,
          'required_outcome_ids':['producer-test','installed-qa'],
          'expected_product_text':'gate-acceptance-product-v1\n',
          'expected_package_hex':(b'PACKAGE\ngate-acceptance-product-v1\n').hex(),
          'baseline':baseline_state.get('artifacts')})
        raw,log=r.operation('release_scenario',{'scenario':str(request)})
        reply=pointer(raw,r.binding.get('response_paths',{}).get('release','/release'))
        require(reply.get('evidence_origin')=='actual-gate','Release result is not identified as actual gate execution')
        require(reply.get('gate_binary_sha256')==digest(r.args.gate),'Release driver used a different gate binary')
        require(reply.get('source',{}).get('commit')==r.context['commit'],'Release evidence came from a different selected commit')
        require(reply.get('upload_attempts')==0,'Dry-run attempted an external upload')
        logs=reply.get('gate_command_logs');require(isinstance(logs,list) and logs,'Actual gate command logs absent')
        for item in logs:
            require(isinstance(item,dict) and item.get('path') and item.get('sha256'),'Gate command log lacks path/digest')
            path=Path(item['path']).resolve()
            require(path.is_relative_to(r.out),'Gate evidence log outside owned run directory')
            require(path.is_file() and digest(path)==item['sha256'],'Gate command log bytes do not match')
            event=json.loads(path.read_text(encoding='utf-8'))
            require(isinstance(event.get('argv'),list) and event.get('argv') and isinstance(event.get('exit_code'),int),'Gate evidence is not a real command record')
            require('stdout' in event and 'stderr' in event,'Original gate outputs absent')
            r.commands.append(str(path.relative_to(r.out)))
        product=reply.get('product',{});package=reply.get('package',{})
        for label,obj in [('product',product),('package',package)]:
            require(obj.get('path') and obj.get('sha256'),label+' identity missing')
            path=Path(obj['path']).resolve();require(path.is_relative_to(r.out),label+' outside test ownership')
            require(path.is_file() and digest(path)==obj['sha256'],label+' bytes differ from reported current digest')
            # Preserve each observation, including the same-size tamper, before the next
            # scenario restores the package. Later file changes cannot erase that witness.
            snapshot = r.out / 'commands' / f'{r.count:03d}-{label}.bin'
            snapshot.write_bytes(path.read_bytes())
            require(digest(snapshot) == obj['sha256'], 'Artifact changed while capturing evidence')
            r.commands.append(snapshot.relative_to(r.out).as_posix())
        require(Path(product['path']).read_bytes()==b'gate-acceptance-product-v1\n','Producer did not create expected actual bytes')
        require(reply.get('compiler_starts_during_admission')==0,'Read-only admission started a compiler')
        events=reply.get('events',[]);names=[e.get('name') for e in events if isinstance(e,dict)]
        order=['producer','producer-test','packaging-admission','package','installed-qa','publication-admission']
        if not negative:
            require(all(x in names for x in order),'Release omitted a required stage')
            require([names.index(x) for x in order]==sorted(names.index(x) for x in order),'Packaging/installed-QA/publication dependency cycle or wrong order')
            require(reply.get('packaging_admission',{}).get('accepted') is True,'Valid packaging refused')
            require(reply.get('publication_admission',{}).get('accepted') is True,'Valid publication refused')
            require(Path(package['path']).read_bytes()==b'PACKAGE\ngate-acceptance-product-v1\n','Actual package bytes differ')
            outcomes=reply.get('outcomes',[])
            require({o.get('id') for o in outcomes if o.get('status')=='passed'}=={'producer-test','installed-qa'},'Valid exact outcome set differs')
            require(all(o.get('outputs')==[] for o in outcomes),'Fixture required tests must remain output-free')
            baseline_state['package_bytes']=Path(package['path']).read_bytes()
            baseline_state['package_mtime_ns']=Path(package['path']).stat().st_mtime_ns
            baseline_state['artifacts']={'product':product,'package':package}
        else:
            adm=reply.get('publication_admission',{})
            require(adm.get('accepted') is False and adm.get('exit_code',0)!=0,'Faulty publication was accepted')
            expected=r.binding.get('error_codes',{}).get(code,code)
            require(expected in [e.get('code') for e in adm.get('errors',[])],'Wrong-cause publication refusal')
            if name!='same-size-tamper':
                require(Path(package['path']).read_bytes()==baseline_state['package_bytes'],'Negative changed product/package bytes instead of the intended outcome/provider fault')
            else:
                b=Path(package['path']).read_bytes();old=baseline_state['package_bytes']
                require(len(b)==len(old) and b!=old,'Tamper control did not preserve size while changing bytes')
                require(Path(package['path']).stat().st_mtime_ns==baseline_state['package_mtime_ns'],'Tamper control did not preserve observed modification time')
            if name=='identity-swap':
                outcomes=reply.get('outcomes',[])
                require(len(outcomes)==2 and {o.get('id') for o in outcomes}!={'producer-test','installed-qa'},'Equal-count identity substitution did not occur')
            if name=='output-free-failure':
                require(any(o.get('id')=='installed-qa' and o.get('status')=='failed' and o.get('outputs')==[] for o in reply.get('outcomes',[])),'The intended output-free test did not actually fail')
            required_status={'cancelled-outcome':{'cancelled'},'pending-outcome':{'pending','running'},'skipped-outcome':{'skipped'}}.get(name)
            if required_status:
                require(any(o.get('id')=='installed-qa' and o.get('status') in required_status and o.get('outputs')==[] for o in reply.get('outcomes',[])),'The intended output-free status was not observed')
            if name=='missing-outcome':
                require({o.get('id') for o in reply.get('outcomes',[])}=={'producer-test'},'The single missing installed-QA outcome was not the actual fault')
        return {'scenario':name,'product_sha256':product['sha256'],'package_sha256':package['sha256'],
                'publication_admission':reply['publication_admission'],'actual_gate_command_logs':len(logs),
                'scope':'Actual configured gate/consumer dry-run scenario; no real provider upload or native installer claim.'}
    def baseline():
        if baseline_state.get('failure'):raise Blocked('Valid release prerequisite failed: '+baseline_state['failure'])
        if 'observation' not in baseline_state:
            start=len(r.commands)
            try:baseline_state['observation']=scenario('valid')
            except (Failure,KeyError,TypeError,ValueError,OSError) as exc:
                baseline_state['failure']=str(exc);raise
            baseline_state['logs']=r.commands[start:]
        r.commands.extend(baseline_state['logs']);return baseline_state['observation']
    def negative(name,code):baseline();return scenario(name,True,code)
    for name,gid,code,title,rids in RELEASE_RULES:
        r.result('TARGET-RELEASE-'+name+'-P',baseline)
        r.result('TARGET-RELEASE-'+name+'-N',lambda n=name,c=code:negative(n,c))


def main():
    ap=argparse.ArgumentParser(description=__doc__)
    ap.add_argument('--gate',required=True,help='Exact actual candidate executable whose bytes are measured')
    ap.add_argument('--native',action='store_true',help='Replay the committed caller locally with the real compilers')
    ap.add_argument('--binding',help='Reviewed real command binding; omission reports BLOCKED')
    ap.add_argument('--engine-sha','--candidate-commit',dest='engine_sha',help='Exact selected engine source commit for workflow binding')
    ap.add_argument('--out',required=True,help='New owned evidence directory')
    args=ap.parse_args()
    if not Path(args.gate).is_file():ap.error('--gate must name a real file; no guessed candidate identity')
    out=Path(args.out)
    if out.exists() and any(out.iterdir()):ap.error('--out must be new or empty; existing evidence is never overwritten')
    r=Runner(args)
    for journey in (journey_plan,journey_workflow,journey_native,journey_release):journey(r)
    return r.finish()


if __name__=='__main__':sys.exit(main())
