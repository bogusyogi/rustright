#!/usr/bin/env python3
"""Independent real child workload and witnesses. Never simulates the gate."""
import hashlib,json,os,subprocess,sys,time
from pathlib import Path

def emit(kind,label,**values):
 row={'kind':kind,'label':label,'time_ns':time.time_ns(),'pid':os.getpid(),'commit':os.getenv('GATE_COMMIT'),'target':os.getenv('GATE_TARGET_DIR'),'build':os.getenv('CARGO_BUILD_BUILD_DIR'),**values}
 fd=os.open(os.environ['ACCEPTANCE_LEDGER'],os.O_WRONLY|os.O_APPEND|os.O_CREAT,0o600)
 try:os.write(fd,(json.dumps(row)+'\n').encode())
 finally:os.close(fd)

def main():
 op,label,*args=sys.argv[1:];emit('start',label)
 if op=='setup':
  p=Path(args[1]);p.parent.mkdir(parents=True,exist_ok=True);p.write_bytes(Path(args[0]).read_bytes());emit('product',label,path=str(p.resolve()),sha256=hashlib.sha256(p.read_bytes()).hexdigest())
 elif op=='setup-mutate-tracked':
  Path(args[0]).write_text('mutated tracked source\n')
 elif op=='symlink':
  p=Path(os.environ['GATE_TARGET_DIR'])/args[0];p.parent.mkdir(parents=True,exist_ok=True);p.unlink(missing_ok=True);p.symlink_to(args[1]);emit('product',label,path=str(p.absolute()))
 elif op=='fingerprint':
  p=Path(args[0]);print(p.read_text().strip());
  if p.read_text().startswith('FAIL'):return 19
 elif op=='native-copy':
  src=Path(os.environ['CARGO_BUILD_BUILD_DIR'])/args[0];dest=Path(os.environ['GATE_TARGET_DIR'])/args[1];dest.parent.mkdir(parents=True,exist_ok=True);dest.write_bytes(src.read_bytes());dest.chmod(0o755);emit('product',label,path=str(dest))
 elif op=='hidden-rust':
  p=subprocess.run(['rustc','--edition','2021',args[0],'-o',args[1]],text=True,capture_output=True);emit('compiler-child',label,code=p.returncode,stdout=p.stdout,stderr=p.stderr)
 elif op=='drop-terminal-reason':
  # Forward the actual gate stream and exit, suppressing only the producer diagnostic.
  with Path(args[0]).open('wb') as raw:
   with subprocess.Popen(args[1:],stdout=subprocess.PIPE,stderr=subprocess.STDOUT) as child:
    for line in child.stdout:
     raw.write(line)
     if line.strip()==b'fixture-producer-failed: broken':continue
     sys.stdout.buffer.write(line)
     sys.stdout.flush()
    code=child.wait()
    emit('launcher-exit',label,code=code,pid_child=child.pid)
    return code
 elif op=='go-build':
  dest=Path(os.environ['GATE_TARGET_DIR'])/args[0];dest.parent.mkdir(parents=True,exist_ok=True)
  p=subprocess.run([args[1],'build','-o',str(dest),'.']);emit('product',label,path=str(dest));return p.returncode
 else:raise ValueError(op)
 emit('end',label);return 0
if __name__=='__main__':raise SystemExit(main())
