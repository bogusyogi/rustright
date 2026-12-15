"""Real fixture producer: copies actual npm archive bytes, records work separately."""
import hashlib,json,os,pathlib,shutil,sys,time
label,source,output=sys.argv[1:]
ledger=pathlib.Path(os.environ['ACCEPTANCE_LEDGER'])
with ledger.open('a') as f: f.write(json.dumps({'kind':'start','label':label,'pid':os.getpid(),'time':time.time()})+'\n')
dest=pathlib.Path(output);dest.parent.mkdir(parents=True,exist_ok=True)
shutil.copyfile(source,dest)
print(json.dumps({'output':str(dest),'sha256':hashlib.sha256(dest.read_bytes()).hexdigest()}))
