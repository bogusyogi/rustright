import unittest
from bench import verified

class Receipts(unittest.TestCase):
    def setUp(self):
        ok=dict(commit='sha',tree='tree',status='pass')
        self.members={'one':dict(status='pass'),'two':dict(status='pass')}
        self.results=[dict(workspace=x,key='original',status='pass') for x in self.members]
        self.doc=dict(**ok,build=dict(**ok,workspaces=self.members),test=dict(**ok,outcomes=self.results,counts={'pass':2,'fail':0,'total':2}))

    def verify(self,*counts):
        return verified(self.doc,'sha','tree',['one','two'],*(counts or (1,1,'pass')))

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

    def test_missing_package(self):
        self.members.pop('one')
        self.assertFalse(self.verify())

if __name__=='__main__':unittest.main()
