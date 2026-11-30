"""Prepare controlled loader overlays from pinned preimage and frozen candidate."""
import hashlib,json,sys
from pathlib import Path
assert sys.flags.isolated and sys.flags.no_site and sys.flags.dont_write_bytecode
source,runtime,template_path=map(Path,sys.argv[1:])
base=source/"experiments/rust-process-owner/ffi/go"
prep=json.loads((runtime/"preparation.json").read_bytes())
rev=json.loads((runtime/"source-revision-v2/revision.json").read_bytes())
template=json.loads(template_path.read_bytes())
assert template["schema"]=="go01-library-custody-control-template-v1"
def pin(p):
 b=p.read_bytes();return {"bytes":len(b),"sha256":hashlib.sha256(b).hexdigest()}
def text_new(p,s):
 with p.open("x",encoding="utf-8",newline="\n") as f:f.write(s)
def json_new(p,o): text_new(p,json.dumps(o,ensure_ascii=False,indent=2)+"\n")
expected={r["path"]:r["postimage"] for r in prep["changes"]+rev["changes"]}
assert len(expected)==7
for path,value in expected.items():assert pin(source/path)==value,path
preimage=runtime/"preimages/bridge_windows.go"
assert pin(preimage)==next(r["preimage"] for r in prep["changes"] if r["path"].endswith("/bridge_windows.go"))
artifacts=runtime/"artifacts"
reports=[]
for kind,input_path in (("baseline",preimage),("candidate",base/"bridge_windows.go")):
 s=input_path.read_text(encoding="utf-8")
 anchor="} bridge;\n"
 assert s.count(anchor)==1
 s=s.replace(anchor,anchor+template["c_overlay"]+"\n")
 anchor="func wide(s string) (C.mh_u16, func(), error) {\n"
 assert s.count(anchor)==1
 s=s.replace(anchor,anchor+"\tgo01WideEntries++ // verification-only entry counter before C allocation\n")
 s+=template["go_overlay"]
 out=artifacts/(kind+"-controlled-bridge.go")
 text_new(out,s)
 overlay={"Replace":{str(base/"bridge_windows.go"):str(out),str(base/"library_custody_oracle_windows_test.go"):str(artifacts/"library_custody_oracle_windows_test.go")}}
 overlay_path=artifacts/(kind+"-overlay.json")
 json_new(overlay_path,overlay)
 reports.append({"kind":kind,"input_sha256":pin(input_path)["sha256"],"output":out.name,"overlay":overlay_path.name})
text_new(artifacts/"library_custody_oracle_windows_test.go",template["oracle"])
report={"schema":"go01-controlled-overlay-preparation-v1","source_head":prep["source_head"],"source_files":[{"path":p,**v} for p,v in sorted(expected.items())],"template":pin(template_path),"overlays":reports,"scope":"One FreeLibrary FALSE result without release, then real Windows FreeLibrary; same original reference. Wide-entry counter before allocation only.","controls_in_production":False}
json_new(runtime/"control-preparation.json",report)
print(json.dumps({"status":"GO01_CONTROLS_PREPARED_SOURCE_FROZEN","overlays":2,"source_files":len(expected),"report":pin(runtime/"control-preparation.json")}))
