"""Data-only verification of retained GT3 native originals.
Arguments: source v1-runtime v3-runtime prior-native-runtime route output-json.
No subprocess, test execution, retries, deletion, source mutation or reconstructed receipts.
V1 source is checked against its retained exact file, never against the final revision.
"""
import hashlib,json,re,sys
from pathlib import Path
assert sys.flags.isolated and sys.flags.no_site and sys.flags.dont_write_bytecode and not sys.flags.optimize
source,v1,v3,prior,route,output=map(Path,sys.argv[1:])
HEAD="b5526b62d50a58eeece1075c1dfcbcee9234c2da"
GUARD="56d6ccee190472cbdacd5f0ec5f7636df3487f27ec208e0776c20c12a22b72f2"
OWNER="e3986f6fae259dccc07653bd1c48e1a1796019550a978f67dbc953dc9583b788"
RUNNER="74ddf8a3610dc6c8f1bfcda4dbc349833bf334baf0f695999196fe5bd340b5fe"
CHANGED="experiments/rust-process-owner/ffi/go/stdio_windows_test.go"
CAMPAIGNS=[
 ("c631-gt3-native-controls-20261130-audit-c-v1","dd46bd574e4319473c5fa39442eb819fbf85f1f520d26a284f94c87e72d6cb7d","v1"),
 ("c631-gt3-native-normal-20261130-audit-c-v1","6b548e96927bd816c45b3bda740b0292d017e9dd88305f70f4eea436eb254923","v1"),
 ("c631-gt3-native-controls-20261130-audit-c-v3","963835d3f88aab9e19e9fc92fc05cd47e0c413bbb17b0a02a3293add340a1fd7","v3"),
 ("c631-gt3-native-normal-20261130-audit-c-v3","b931f417daa70178f03cf3c30ca96218ab545a7e38a33bd1455ee2815988086a","v3")]
def pin(p):
 b=p.read_bytes();return {"bytes":len(b),"sha256":hashlib.sha256(b).hexdigest()}
def same(r,p):assert pin(p)=={k:r[k] for k in ("bytes","sha256")},str(p)
def tests_expected(name,revision):
 held="TestPipeEOFWatchdogHeldCompletion"
 late="TestPipeEOFWatchdogLateCompletionKeepsTimeoutAndErrors"
 ready="TestPipeEOFWatchdogReadyBothPreservesDeadlines"
 eof=["TestStdioPipeEOFHasNoHiddenParentWriter","TestStdioGoPipesCarryBinaryInputAndReachEOF"]
 if name=="old-order-eof-held-controls":return {x:"FAIL" for x in (held,held+"/reader-held",held+"/close-held")}
 if name=="first-repair-ready-both-control":return {ready:"FAIL"}
 if name=="candidate-eof-controls":
  names=[held,held+"/reader-held",held+"/close-held",late,late+"/late-EOF",late+"/late-errors"]
  if revision=="v3":names.append(ready)
  return {x:"PASS" for x in names}
 if name=="final-strict-receipt-eof-roots":return {x:"PASS" for x in eof}
 assert name=="normal-eof-readers-stop-and-root-exit"
 return {x:"PASS" for x in eof+["TestIOCancelWaitDoesNotCloseBlockedWriter","TestIOCanceledObserverCanResumeNormalDrainWithoutStop","TestIORootExitIsNotOutputEOFWhileDescendantLives","TestIONativeSettlementDoesNotDiscardUnreadFinalBytes","TestIOEndpointOwnerCanInterruptReadWithoutStoppingChild"]}
assert pin(route/"run_wave_commands_v2.py")["sha256"]==RUNNER
assert pin(route.parent/"cache-continuation-20261124-owner-v3/guard-custody.py")["sha256"]==GUARD
runtime_by_revision={"v1":v1,"v3":v3}
inputs_by_revision={}
for revision,runtime in runtime_by_revision.items():
 inputs=json.loads((runtime/"qualification-inputs.json").read_bytes())
 assert inputs["base_head"]==HEAD and inputs["old_v6_used"] is False
 for item in inputs["source_files"]:
  actual=v3/"artifacts/stdio_windows_test.v1.go" if revision=="v1" and item["path"]==CHANGED else source/item["path"]
  same(item,actual)
 for key,base in (("controlled_files",runtime),("reused_native",prior),("rust_source_files",source/"experiments/rust-process-owner")):
  for item in inputs[key]:same(item,base/item["path"])
 for item in inputs["rust_source_files"]:same(item,prior/"normal"/item["path"])
 for item in inputs["toolchain"]:same(item,Path(item["path"]))
 for key,filename in (("source_freeze","source-freeze.json"),("control_preparation","control-preparation.json")):same(inputs[key],runtime/filename)
 assert [len(inputs[k]) for k in ("source_files","rust_source_files","reused_native","controlled_files","toolchain")]==[27,14,2,4,5]
 inputs_by_revision[revision]=inputs
assert inputs_by_revision["v1"]["rust_source_files"]==inputs_by_revision["v3"]["rust_source_files"]
assert inputs_by_revision["v1"]["reused_native"]==inputs_by_revision["v3"]["reused_native"]
sf=json.loads((v3/"source-freeze.json").read_bytes())
same(sf["preimage"],v3/"artifacts/stdio_windows_test.preimage.go")
same(sf["patch"],v3/"artifacts/source-delta.patch")
report={"schema":"gt3-original-native-receiving-v1","source_head":HEAD,"status":"PASS","tools":{"runner_sha256":RUNNER,"guard_sha256":GUARD,"native_owner_sha256":OWNER},"inputs":{revision:pin(runtime/"qualification-inputs.json") for revision,runtime in runtime_by_revision.items()},"runs":[]}
for run_name,expected_sha,revision in CAMPAIGNS:
 inputs=inputs_by_revision[revision]
 runtime=runtime_by_revision[revision]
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
 expected_files={}
 for key,base in (("source_files",source),("rust_source_files",source/"experiments/rust-process-owner"),("controlled_files",runtime),("reused_native",prior)):
  for item in inputs[key]:
   path=base/item["path"]
   identifier=item["path"] if key=="source_files" else "experiments/rust-process-owner/"+item["path"] if key=="rust_source_files" else str(path)
   expected_files[identifier]=item["sha256"]
 for item in inputs["toolchain"]:expected_files[item["path"]]=item["sha256"]
 for filename in ("qualification-inputs.json","source-freeze.json","control-preparation.json"):expected_files[str(runtime/filename)]=pin(runtime/filename)["sha256"]
 assert set(cfg["observed_files"])==set(expected_files)
 for step,observed in zip(cfg["steps"],r["step_inputs"]):
  assert not step.get("mutates_inputs",False)
  assert observed["name"]==step["name"] and observed["files"]==expected_files,step["name"]
 row={"revision":revision,"observed_input_files":len(expected_files),"name":run_name,"receipt":receipt_pin,"config":pin(cfg_path),"root_receiving":pin(run/"root-receiving.json"),"controller_exit_code":receiving["controller_exit_code"],"original_controller_reaped":True,"controller_capture_handles_closed":True,"commands":[]}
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
   item["race_enabled"]="-race" in c["argv"];assert item["race_enabled"]
   assert "-tags" not in c["argv"]
   assert "WARNING: DATA RACE" not in stdout+Path(c["stderr"]).read_text(encoding="utf-8")
   cases=re.findall(r"(?m)^\s*--- (PASS|FAIL): ([^\s]+)",stdout)
   item["tests"]=[{"name":test,"result":result} for result,test in cases]
   expected_tests=tests_expected(name,revision)
   assert len(cases)==len(expected_tests) and {test:result for result,test in cases}==expected_tests,(name,cases)
   if name=="first-repair-ready-both-control":
    m=re.search(r"GT3_READY_BOTH_WORK iterations=64 late_read_successes=(\d+)",stdout)
    assert m and int(m.group(1))==31
    item["observed_late_work_successes"]=31
   if name=="candidate-eof-controls" and revision=="v3":
    assert "GT3_READY_BOTH_WORK iterations=64 late_read_successes=0" in stdout
    item["observed_late_work_successes"]=0
   item["markers"]=[line.strip().split(": ",1)[-1] for line in stdout.splitlines() if "GT3_" in line]
  row["commands"].append(item)
 report["runs"].append(row)
report["commands_verified"]=sum(len(r["commands"]) for r in report["runs"])
report["streams_verified"]=2*report["commands_verified"]
report["intentional_failed_commands"]=[c["name"] for r in report["runs"] for c in r["commands"] if c["exit_code"]!=0]
assert report["commands_verified"]==18 and len(report["intentional_failed_commands"])==2
with output.open("x",encoding="utf-8",newline="\n") as f:json.dump(report,f,indent=2);f.write("\n")
print(json.dumps({"status":"GT3_ORIGINAL_NATIVE_INPUTS_AND_STREAMS_RECEIVED","original_runs":len(report["runs"]),"commands":report["commands_verified"],"streams":report["streams_verified"],"actual_failed_commands":len(report["intentional_failed_commands"]),"output":pin(output)}))
