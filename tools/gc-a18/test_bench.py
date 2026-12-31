import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
from bench import next_observation,standard_failures, diagnostic, verified, preflight_receipt
import json

class Receipts(unittest.TestCase):
    def test_observation_requires_progress_and_only_a_bounded_compile(self):
        row=dict(exit=2,work_s=590,ledger='fail',matching_rows=1,matching_runs=1,test_counts={'not-run':19})
        logs=[dict(phase='release',compiled=['crate@1'],fresh=670)]
        previous=next_observation(row,logs,None)
        self.assertTrue(previous)
        self.assertIsNone(next_observation(row,logs,previous))
        self.assertTrue(next_observation(row,[dict(logs[0],fresh=671)],previous))
        for changes in [dict(work_s=550),dict(exit=1),dict(matching_rows=0),dict(matching_runs=2),
                        dict(test_counts={'fail':1}),dict(checks=['standard']),dict(ledger='pass')]:
            self.assertIsNone(next_observation(dict(row,**changes),logs,None))
        self.assertIsNone(next_observation(row,[dict(logs[0],errors=['E0432'])],None))
        self.assertIsNone(next_observation(row,[],None))

    def setUp(self):
        ok=dict(commit='sha',tree='tree',status='pass')
        self.members={'one':dict(status='pass'),'two':dict(status='pass')}
        self.results=[dict(workspace=x,name='test:1',key='original',status='pass') for x in self.members]
        self.doc=dict(**ok,build=dict(**ok,workspaces=self.members),test=dict(**ok,outcomes=self.results,counts={'pass':2,'fail':0,'total':2}))

    def verify(self,*counts):
        return verified(self.doc,'sha','tree',['one','two'],*(counts or (1,1,'pass')))

    def test_standard_categories_hide_excerpts_and_reject_unrelated_logs(self):
        with TemporaryDirectory() as root:
            home=Path(root)
            path=home/'logs'/'checks'/'repo'/'commit'/'standard.log'
            path.parent.mkdir(parents=True)
            text='Q1 crates/rightkit-qa/src/guard.rs PRIVATE [q1 ac1d50afa843337d]\nP9 ../PRIVATE PRIVATE\n'
            path.write_text(text,encoding='utf8')
            check={'id':'standard','status':'fail','log':str(path)}
            self.assertEqual(standard_failures(check,home),[
                {'rule':'Q1','source':'crates/rightkit-qa/src/guard.rs','key':'ac1d50afa843337d'},
                {'rule':'P9'}])
            self.assertEqual(standard_failures({**check,'status':'pass'},home),[])
            other=home/'standard.log'
            other.write_text(text,encoding='utf8')
            self.assertEqual(standard_failures({**check,'log':str(other)},home),[{'rule':'no_log'}])

    def test_diagnostics(self):
        def err(level):
            return json.dumps(dict(reason='compiler-message',target={'name':'lib_test'},
                message=dict(level=level, code={'code':'clippy::needless_borrow'},rendered='PRIVATE',
                             spans=[dict(is_primary=True,file_name='PRIVATE/lib.rs',line_start=12)]))).encode()
        self.assertIsNone(diagnostic(err('warning')))
        self.assertEqual(diagnostic(err('error')),dict(kind='compiler',target='lib_test',
            source='lib.rs',line=12,code='clippy::needless_borrow'))
        self.assertIsNone(diagnostic(b'{oops'))
        self.assertEqual(diagnostic(b'error: could not compile `right-test` because of PRIVATE'),{'kind':'compile','package':'right-test'})
        self.assertEqual(diagnostic(b'error: failed to run custom build command for PRIVATE'),{'kind':'build-script'})
        self.assertEqual(diagnostic(b'error: failed to run custom build command for `glib-sys v0.1.2`'),{'kind':'build-script','package':'glib-sys'})
        self.assertEqual(diagnostic(b'  The system library `glib-2.0` required by crate `glib-sys` was not found.'),{'kind':'system-library','library':'glib-2.0','package':'glib-sys'})
        self.assertEqual(diagnostic(b'error: PRIVATE'),{'kind':'unclassified'})

    def test_complete(self):
        self.assertTrue(self.verify())

    def test_run_and_ledger(self):
        for values in [(0,1,'pass'),(1,0,'pass'),(2,1,'pass'),(1,2,'pass'),(1,1,'fail')]:
            self.assertFalse(self.verify(*values))

    def test_missing_and_duplicate(self):
        self.results[1]=self.results[0]
        self.assertFalse(self.verify())

    def test_false_pass(self):
        self.results[0]['status']='not-run'
        self.assertFalse(self.verify())

    def test_wrong_tree(self):
        self.doc['test']['tree']='other'
        self.assertFalse(self.verify())

    def test_extra_outcomes_and_unique_identity(self):
        self.results.append(dict(workspace='two',name='test:2',key='extra',status='pass'))
        self.doc['test']['counts'].update({'total':3,'pass':3})
        def valid():
            return verified(self.doc,'sha','tree',['one','two'],1,1,'pass',{'two':2})
        self.assertTrue(valid())
        self.results[-1]['name']='test:1'
        self.assertFalse(valid())
        self.results[-1]['name']='test:2'
        self.results[-1]['key']=''
        self.assertFalse(valid())

    def test_preflight_scope(self):
        doc=dict(commit='sha',tree='tree',named=['one','two'],status='pass',
                 checks=[dict(id='standard',status='pass'),dict(id='lint',status='cached')],
                 counts={'fail':0,'pass':2,'total':2})
        def valid():return preflight_receipt(doc,'sha','tree',['two','one'])
        self.assertTrue(valid())
        doc['checks'][1]['status']='not-run'
        self.assertFalse(valid())
        doc['checks'][1]['status']='pass'
        doc['named'].pop()
        self.assertFalse(valid())
        doc['named'].append('two')
        doc['checks'][0]['id']='lint'
        self.assertFalse(valid())

    def test_missing_package(self):
        self.members.pop('one')
        self.assertFalse(self.verify())

if __name__=='__main__':unittest.main()
