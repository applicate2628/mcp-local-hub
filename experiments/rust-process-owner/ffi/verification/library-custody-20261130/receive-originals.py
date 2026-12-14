"""Data-only receipt verification; preserves actual negative command failure.
Arguments: source runtime prior-native-runtime route output-json.
No subprocess, retry, test execution, remote write, deletion, or claimed receipt reconstruction.
"""
import hashlib,json,re,sys
from pathlib import Path
assert sys.flags.isolated and sys.flags.no_site and sys.flags.dont_write_bytecode and not sys.flags.optimize
source,runtime,prior,route,output=map(Path,sys.argv[1:])
HEAD="765dbb5a954500f5e9f34d88f62b5eae19da83dd"
GUARD="56d6ccee190472cbdacd5f0ec5f7636df3487f27ec208e0776c20c12a22b72f2"
OWNER="e3986f6fae259dccc07653bd1c48e1a1796019550a978f67dbc953dc9583b788"
RUNNER="74ddf8a3610dc6c8f1bfcda4dbc349833bf334baf0f695999196fe5bd340b5fe"
CAMPAIGNS=[["c631-go01-preparation-observation-20261130-audit-c-v1","b18a4aa85c75e886f11caef38b04fd98a4ea226c092df283fc66235775fad9a2"],["c631-go01-source-preparation-20261130-audit-c-v1","c8313e77c285d100b6bf9f1805c6d632e9bd80b13831e9e470777c2fbb5743f8"],["c631-go01-source-revision-20261130-audit-c-v2","998c52c70303c2c9e156e13010b64476f82daab7022521afe78792cb1b17198f"],["c631-go01-benign-loader-fixtures-20261130-audit-c-v1","41da9c4c9acdfe77f3abe9ffbc03877cffad4311e5b205aad34778efb41ec21b"],["c631-go01-controls-preparation-20261130-audit-c-v1","3353ce49734a7df9b2229e8ecd4a61b2ae65caef9914bec27caa0b855bb176ba"],["c631-go01-native-controls-20261130-audit-c-v1","b1e033cf602b0d998c20e93bdd69a8e1d131783dea9f172b67f050b52c207a6d"],["c631-go01-native-normal-20261130-audit-c-v1","76a4d4fbaba001e53b6611d5e5afd3b4e6eb246b713d3d311ae4b21921e5c820"]]
def pin(p):
 b=p.read_bytes();return {"bytes":len(b),"sha256":hashlib.sha256(b).hexdigest()}
def same(r,p):assert pin(p)=={k:r[k] for k in ("bytes","sha256")},str(p)
assert pin(route/"run_wave_commands_v2.py")["sha256"]==RUNNER
assert pin(route.parent/"cache-continuation-20261124-owner-v3/guard-custody.py")["sha256"]==GUARD
inputs=json.loads((runtime/"qualification-inputs.json").read_bytes())
assert inputs["source_head"]==HEAD
for key,base in (("source_files",source),("controlled_files",runtime),("fixture_files",runtime),("reused_native",prior),("rust_source_files",source/"experiments/rust-process-owner")):
 for row in inputs[key]:same(row,base/row["path"])
prep=json.loads((runtime/"preparation.json").read_bytes())
same(prep["native_artifact_reuse"]["original_manifest"],prior/"native-artifacts.json")
for row in inputs["rust_source_files"]:same(row,prior/"normal"/row["path"])
report={"schema":"go01-original-native-receiving-v1","source_head":HEAD,"status":"PASS","tools":{"runner_sha256":RUNNER,"guard_sha256":GUARD,"native_owner_sha256":OWNER},"inputs":pin(runtime/"qualification-inputs.json"),"runs":[]}
for run_name,expected_sha in CAMPAIGNS:
 run=route/"runs"/run_name
 receipt_path=run/"receipt.json"
 receipt_pin=pin(receipt_path)
 assert receipt_pin["sha256"]==expected_sha
 r=json.loads(receipt_path.read_bytes())
 cfg_path=route/(run_name+".json")
 cfg=json.loads(cfg_path.read_bytes())
 receiving=json.loads((run/"root-receiving.json").read_bytes())
 assert r["config_sha256"]==pin(cfg_path)["sha256"]
 assert r["status"]=="PASS" and r["expected_head"]==HEAD and Path(r["source"])==source
 assert r["guard_sha256"]==GUARD and r["command_quiescence"]["complete"] is True
 assert receiving["controller_exit_code"]==0
 assert receiving["original_controller_reaped"] is True and receiving["controller_capture_handles_closed"] is True
 assert receiving["receipt_sha256"]==expected_sha
 steps=[{"name":"head","argv":["git","rev-parse","HEAD"],"expected_exit":0}]+cfg["steps"]
 assert len(steps)==len(r["commands"])==len(r["command_quiescence"]["commands"])
 assert r["steps_received"]==[s["name"] for s in cfg["steps"]]
 assert len(r["step_inputs"])==len(cfg["steps"])
 row={"name":run_name,"receipt":receipt_pin,"config":pin(cfg_path),"root_receiving":pin(run/"root-receiving.json"),"controller_exit_code":receiving["controller_exit_code"],"original_controller_reaped":True,"controller_capture_handles_closed":True,"commands":[]}
 for step,c,q in zip(steps,r["commands"],r["command_quiescence"]["commands"]):
  name=step["name"];expected=step.get("expected_exit",0)
  assert c["argv"][1:]==step["argv"][1:] and Path(c["cwd"])==source
  assert Path(c["argv"][0]).stem.casefold()==Path(step["argv"][0]).stem.casefold()
  assert c["exit_code"]==expected and c["command_success"]==(expected==0)
  assert c["captures_measured"] is True and c["stdin_mode"]=="null"
  assert q["name"]==name and q["state"]=="complete" and q["direct_exit_known"] is True
  assert c["quiescence_state"]=="complete"
  for flag in ("timed_out","work_deadline_exceeded","cleanup_deadline_exceeded","before_resume_deadline_exceeded"):assert c[flag] is False
  for flag in ("original_owner_retained","original_readers_retained","original_readers_joined","before_resume_entered","before_resume_returned"):assert c[flag] is True
  n=c["native"]
  assert n["direct_exit_code"]==expected and n["direct_reaped"] is True and n["active_zero"] is True
  assert n["handles_closed"] is True and n["job_terminated"] is False and n["issues"]==[]
  assert c["native_owner"]["sha256"]==OWNER and pin(Path(c["native_owner"]["path"]))["sha256"]==OWNER
  completed=c["completion_receiving"]
  assert completed["lifecycle_state"]=="CLOSED" and completed["native"]==n and completed["io"]==c["io"]
  assert completed["original_owner_retained"] is True and completed["original_readers_joined"] is True
  assert completed["stdin_mode"]=="null" and completed["stdin"]=={}
  assert len(c["worker_join_observations"])==2
  streams={}
  for stream in ("stdout","stderr"):
   path=Path(c[stream]);assert path==run/(name+"."+stream+".txt")
   raw=path.read_bytes();p=pin(path);io=c["io"][stream]
   assert p["sha256"]==c[stream+"_sha256"] and len(raw)==io["bytes_seen"]==io["bytes_stored"]
   for flag in ("acquired","worker_started","worker_complete","eof","pipe_close_returned","capture_close_returned"):assert io[flag] is True
   assert io["error"] is None and io["limit_exceeded"] is False
   joins=[x for x in c["worker_join_observations"] if x["name"]==name+"-"+stream]
   assert len(joins)==1
   j=joins[0]
   assert j["joined"] is True and j["alive_after"] is False and j["join_attempted"] is True and j["join_error_count"]==0
   for flag in ("worker_complete","eof","pipe_close_returned","capture_close_returned"):assert j["stream_after"][flag] is True
   streams[stream]={**p,"bytes_seen":io["bytes_seen"],"bytes_stored":io["bytes_stored"],"eof":True,"pipe_closed":True,"capture_closed":True,"reader_joined":True}
  stdout=Path(c["stdout"]).read_text(encoding="utf-8")
  if name=="head":assert stdout.strip()==HEAD
  for marker in step.get("stdout_contains",[]):assert marker in stdout,(name,marker)
  item={"name":name,"expected_exit":expected,"exit_code":c["exit_code"],"command_success":c["command_success"],"lifecycle_state":"CLOSED","native":n,"original_owner_retained":True,"original_readers_retained":True,"original_readers_joined":True,"stdin_mode":"null","streams":streams}
  if "test" in c["argv"] and Path(c["argv"][0]).stem=="go":
   assert "-count=1" in c["argv"] and "SKIP:" not in stdout
   item["go_run_pattern"]=c["argv"][c["argv"].index("-run")+1]
   item["build_tags"]=c["argv"][c["argv"].index("-tags")+1]
   cases=re.findall(r"(?m)^\s*--- (PASS|FAIL): ([^\s]+)",stdout)
   item["tests"]=[{"name":test,"result":result} for result,test in cases]
   item["markers"]=[line.strip().split(": ",1)[-1] for line in stdout.splitlines() if "GO01_" in line]
  row["commands"].append(item)
 report["runs"].append(row)
report["commands_verified"]=sum(len(r["commands"]) for r in report["runs"])
report["streams_verified"]=2*report["commands_verified"]
report["intentional_failed_commands"]=[c["name"] for r in report["runs"] for c in r["commands"] if c["exit_code"]!=0]
assert report["commands_verified"]==45 and len(report["intentional_failed_commands"])==3
with output.open("x",encoding="utf-8",newline="\n") as f:json.dump(report,f,indent=2);f.write("\n")
print(json.dumps({"status":"GO01_ORIGINAL_NATIVE_INPUTS_AND_STREAMS_RECEIVED","original_runs":len(report["runs"]),"commands":report["commands_verified"],"streams":report["streams_verified"],"actual_failed_commands":len(report["intentional_failed_commands"]),"output":pin(output)}))
