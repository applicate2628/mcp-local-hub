"""Prelaunch DATA checks shared by both profiles. This module never grants ownership."""
import hashlib
import json
import os
from pathlib import Path
import re
import stat

def require(ok,message):
    if not ok:raise RuntimeError(message)


def sha(path):
    with Path(path).open("rb") as stream:return hashlib.file_digest(stream,"sha256").hexdigest()


def ordinary(path,directory=False):
    path=Path(path)
    require(path.is_absolute() and ".." not in path.parts,"absolute clean input path required")
    for p in (*reversed(path.parents),path):
        info=p.lstat()
        require(not stat.S_ISLNK(info.st_mode) and not getattr(info,"st_file_attributes",0)&0x400,
                "ordinary non-reparse input required")
    require(path.is_dir() if directory else path.is_file(),"unexpected input type")
    return path


def pin(row):
    require(isinstance(row,dict) and set(row)=={"path","sha256"}
            and isinstance(row["path"],str) and isinstance(row["sha256"],str)
            and re.fullmatch("[0-9a-f]{64}",row["sha256"]),"unfilled concrete path/SHA256 input")
    path=ordinary(row["path"])
    require(str(path)==row["path"] and sha(path)==row["sha256"],"input bytes differ: "+str(path))
    return path


def read(row):
    return json.loads(pin(row).read_text(encoding="utf-8-sig"))


def check_operands(cfg, values):
    # driver_flags encodes a second-level Go -exec argument. An inner quoted
    # token cannot survive the driver's outer quoting pass.
    for token in (cfg["tools"]["python"]["path"], values["INPUTS_PATH_REPR"], cfg["runs_root"]):
        require(not re.search(r"""[\s'"]""", token), "unsupported nested quote in Go -exec path")
    source, trash = Path(cfg["source_dir"]), Path(cfg["trash_root"])
    require(trash.is_absolute() and trash != Path(trash.anchor) and ".." not in trash.parts
            and not os.path.isreserved(trash) and trash.drive.casefold() == source.drive.casefold(),
            "resource recovery needs an ordinary same-volume trash directory")
    for location in (source, Path(cfg["task_root"]), Path(cfg["short_temp_parent"])):
        require(not trash.is_relative_to(location) and not location.is_relative_to(trash),
                "trash must be separate from source, workspace and temporary scopes")
    require(not os.path.lexists(trash / ("full-go-" + cfg["run_name"])), "trash run scope already exists")


def receive_grants(cfg, values, request, received, copier_digest):
    """Only the original root may issue the independent producer and single copy grants."""
    PRODUCER = Path(values["PRODUCER_REPR"])
    RUNS, SHORT = Path(values["RUNS_PATH_REPR"]), Path(cfg["short_temp_parent"])
    accepted = read(request["producer_acceptance"])
    custody = read(request["cache_custody"])
    require(accepted.get("schema")=="root-final-source-producer-acceptance-v1"
            and accepted.get("status")=="SAME_SOURCE_HELPERS_AND_PRODUCTS_ACCEPTED_ORIGINAL_CLOSED"
            and accepted.get("root_acceptance") is True
            and tuple(accepted.get(k) for k in ("source_commit","source_tree","source_file_count"))==
                tuple(cfg[k] for k in ("source_commit","source_tree","source_file_count"))
            and accepted.get("native_DATA_receiver_sha256")==cfg["producer_receiving"]["sha256"]
            and accepted.get("plan_sha256")==received["plan_sha256"]
            and accepted.get("parent_sha256")==cfg["cache_parent"]["sha256"]
            and accepted.get("execution_sha256")==received["execution_sha256"]
            and accepted.get("outer_sha256")==received["outer_sha256"],
            "independent Root acceptance of this exact producer is required")
    require(custody.get("schema")=="root-closed-producer-cache-handoff-grant-v1"
            and custody.get("status")=="ONE_FINAL_RUNTIME_COPY_AUTHORIZED"
            and custody.get("root_acceptance") is True
            and tuple(custody.get(k) for k in ("source_commit","source_tree","source_file_count"))==
                tuple(cfg[k] for k in ("source_commit","source_tree","source_file_count"))
            and custody.get("producer",{}).get("root_DATA_receiving")==cfg["producer_receiving"]
            and custody["producer"]["root_independent_acceptance"]==request["producer_acceptance"]
            and Path(custody.get("recipient",""))==RUNS/cfg["run_name"]
            and Path(custody.get("recipient_short_temp_parent",""))==SHORT
            and all(Path(custody["donors"][key])==PRODUCER/"private"/leaf
                    for key,leaf in (("GOCACHE","go-build"),("GOMODCACHE","go-mod")))
            and custody.get("copier_template_sha256")==copier_digest
            and custody.get("full_acceptance_result_inherited") is False
            and custody.get("separate_final_runtime_review_and_grant_required") is True,
            "one exact current producer cache handoff grant is required")

    for pair in (request["producer_acceptance"], request["cache_custody"]):
        cfg["input_files"][pair["path"]] = pair["sha256"]


def validate(cfg, values, parent, received, command_product_pins):
    SOURCE = Path(values["SOURCE_REPR"])
    RUNS, SHORT = Path(values["RUNS_PATH_REPR"]), Path(cfg["short_temp_parent"])
    SOURCE_COMMIT,SOURCE_TREE,SOURCE_FILE_COUNT=(cfg.get(k) for k in
            ("source_commit","source_tree","source_file_count"))
    require(isinstance(SOURCE_COMMIT,str) and re.fullmatch("[0-9a-f]{40}",SOURCE_COMMIT)
            and isinstance(SOURCE_TREE,str) and re.fullmatch("[0-9a-f]{40}",SOURCE_TREE)
            and type(SOURCE_FILE_COUNT) is int and SOURCE_FILE_COUNT>0,
            "exact final commit/tree/count from the received root map required")
    fields={"schema","task_root","source_dir","source_commit","source_tree","source_file_count",
            "source_context","source_snapshot","product_snapshot","runs_root","run_name","trash_root",
            "short_temp_parent","tools","guard","windows_job","controllers","canonical_tools",
            "serena_preparation_tools","product","native_product","command_product","cache_copy","cache_source","cache_parent",
            "closed_producer_receipts","producer_receiving","helper_applicability","product_receiving",
            "serena_tool_materialization","serena_tool_receiving","input_files","environment","outer_seconds","acceptance","cli_owner_protocol"}
    fields.add("native_compiler")
    if values["PROFILE"] == "b":
        fields.remove("command_product")
    require(set(cfg)==fields and cfg["schema"]=="literal-successor-inputs-v2","explicit complete successor schema required")
    bindings=read(cfg["helper_applicability"])
    current_snapshot=read(cfg["source_snapshot"])
    current_freeze=read(cfg["source_context"])
    compiled_pair=received["compiled_outputs"]["compiled_inputs"]
    compiled=read({k:compiled_pair[k] for k in ("path","sha256")})
    preparation_pair=received["compiled_outputs"]["preparation"]
    preparation=read({k:preparation_pair[k] for k in ("path","sha256")})
    require(bindings.get("schema")=="successor-helper-build-bindings-v1"
            and bindings.get("source_root")==str(SOURCE)
            and (bindings.get("source_commit"),bindings.get("source_tree"))==
                (cfg["source_commit"],cfg["source_tree"])
            and compiled.get("schema")=="successor-compiled-inputs-v1"
            and compiled.get("status")=="COMPILED_DATA_ONLY"
            and compiled.get("binding")==cfg["helper_applicability"]
            and tuple(compiled.get(k) for k in ("source_commit","source_tree","source_file_count"))==
                tuple(cfg[k] for k in ("source_commit","source_tree","source_file_count"))
            and compiled.get("preparation")==preparation_pair
            and preparation.get("binding")==cfg["helper_applicability"]
            and preparation.get("source_commit")==cfg["source_commit"]
            and preparation.get("source_tree")==cfg["source_tree"]
            and preparation.get("source_file_count")==cfg["source_file_count"]
            and preparation.get("all_export_source_bytes_equal") is True
            and preparation.get("tracked_source_mutated") is False
            and current_snapshot.get("head")==cfg["source_commit"]
            and len(current_snapshot.get("files",{}))==cfg["source_file_count"]
            and current_freeze.get("source_root")==str(SOURCE)
            and current_freeze.get("source_map_sha256")==bindings["source_map"]["sha256"]
            and current_freeze.get("git_map_sha256")==bindings["source_git_map"]["sha256"]
            and bindings.get("runtime_snapshot")==cfg["source_snapshot"]
            and compiled.get("publisher_snapshot")==preparation.get("publisher_snapshot")==cfg["product_snapshot"]
            and all(compiled.get(k) is False for k in
                    ("full_acceptance_executed","qualification_passed","native_authority_transferred")),
            "new helper compiler Source identity and exact path lineage differ")
    parent_argv=parent.get("argv",[])
    require(len(parent_argv)==8 and parent_argv[1:4]==["-I","-S","-B"]
            and parent_argv[6:]==[received["plan_sha256"],"--worker"]
            and parent.get("plan_sha256")==received["plan_sha256"]
            and parent.get("execution_sha256")==received["execution_sha256"],
            "actual new compiler original parent invocation differs")
    plan=read({"path":parent_argv[5],"sha256":received["plan_sha256"]})
    require(plan.get("schema")=="fresh-owned-commands-v1" and plan.get("reviewed") is True
            and plan.get("output")==bindings["output_root"]
            and len(plan.get("commands",[]))==12
            and all(plan["input_files"].get(str(SOURCE/relative))==digest
                    for relative,digest in current_snapshot["files"].items()),
            "actual compiler plan does not bind every current Source file")
    command_map={row["name"]:row for row in plan["commands"]}
    role_targets = values["ROLE_TARGETS_REPR"]
    require(set(bindings.get("binaries",{}))==set(compiled.get("binaries",{}))==
            set(cfg["controllers"])==set(role_targets),"six newly compiled helper roles required")
    for role,target in role_targets.items():
        image=compiled["binaries"][role]
        command=command_map["build-"+role]
        flags="-ldflags=-H=windowsgui" if role=="namespace" else "-ldflags="
        expected=[cfg["tools"]["go"]["path"],"build","-p=1","-mod=readonly","-trimpath=false",flags,"-o",image["path"],target]
        require(image==received["compiled_outputs"]["binaries"][role]
                and image["path"]==bindings["binaries"][role]
                and {k:image[k] for k in ("path","sha256")}==cfg["controllers"][role]
                and command["argv"]==expected and command["cwd"]==str(SOURCE)
                and command["executable_sha256"]==cfg["tools"]["go"]["sha256"],
                "helper image does not come from the exact current compiled checkout: "+role)
    staged=compiled.get("staged_sources",{})
    require(len(staged)==7 and staged==preparation.get("staged_sources"),
            "exact seven new auxiliary source copies are required")
    for role,sources in bindings["auxiliary_sources"].items():
        for leaf,pair in sources.items():
            target=str(SOURCE/".scratch"/bindings["scope_names"][role]/leaf)
            require(staged[target]["sha256"]==pair["sha256"]
                    and received["compiled_outputs"]["staged_sources"][target]["sha256"]==pair["sha256"]
                    and plan["input_files"].get(pair["path"])==pair["sha256"],
                    "new helper staged source differs from its actual compiler plan")
    for name in ("product","native_product"):
        product=received["compiled_outputs"]["products"][name]
        inputs=read({k:product["inputs"][k] for k in ("path","sha256")})
        require({k:product["inputs"][k] for k in ("path","sha256")}==cfg[name]["inputs"]
                and inputs.get("schema")=="current-source-product-receiver-inputs-v1"
                and inputs.get("source_commit")==cfg["source_commit"]
                and inputs["actual_product"]["path"]==cfg[name]["bundle_root"]
                and all(cfg["input_files"].get(str(Path(cfg[name]["bundle_root"])/rel))==row["sha256"]
                        for rel,row in product["files"].items()),
                "same-producer current Product role differs from actual Root receiving")
    stock=read(cfg["serena_tool_materialization"])
    stock_root=read(cfg["serena_tool_receiving"])
    require(stock.get("schema")=="stock-serena-tool-data-materialization-v1"
            and stock.get("file_count")==len(stock.get("files",{}))==3316 and stock.get("bytes")==95889942
            and stock.get("serena_preparation_tools")==cfg["serena_preparation_tools"]
            and all(cfg["input_files"].get(row["path"])==row["sha256"] for row in stock["files"].values())
            and stock_root.get("schema")=="root-stock-serena-tool-readiness-receiving-v1"
            and stock_root.get("status")=="STOCK313_UV0139_TOOL_READINESS_ACCEPTED"
            and stock_root.get("source_context")==cfg["source_context"]
            and stock_root.get("source_commit")==cfg["source_commit"]
            and stock_root.get("serena_preparation_tools")==cfg["serena_preparation_tools"]
            and stock_root.get("stock_materialization_sha256")==cfg["serena_tool_materialization"]["sha256"]
            and stock_root.get("interpreter_abi",{}).get("version")=="3.13.18"
            and stock_root["interpreter_abi"].get("soabi")=="cp313-win_amd64"
            and stock_root.get("uv_version","").startswith("uv 0.13.9 ")
            and stock_root.get("host_guest_exit")==0 and stock_root.get("package_install") is False,
            "exact previously received stock interpreter/tool files required; readiness is not an install")

    freeze=read(cfg["source_context"])
    require(freeze.get("schema")=="root-committed-source-freeze-v1" and freeze.get("status")=="PASS"
            and freeze.get("source_root")==str(SOURCE) and freeze.get("source")==SOURCE_COMMIT
            and freeze.get("tree")==SOURCE_TREE and freeze.get("tracked_files")==SOURCE_FILE_COUNT,
            "final committed root Source freeze differs")
    require(Path(cfg["runs_root"])==RUNS and Path(cfg["short_temp_parent"])==SHORT
            and not os.path.lexists(RUNS) and not os.path.lexists(SHORT),
            "fresh exact approved final run and short-temp parents required")
    ordinary(RUNS.parent,True)
    ordinary(Path(cfg["trash_root"]),True)
    require(type(cfg["outer_seconds"]) is int and 1800<=cfg["outer_seconds"]<=86400,"bounded original outer deadline required")
    require(set(cfg["tools"])=={"go","git","gcc","pwsh","python"}
            and set(cfg["controllers"])=={"contained","namespace","job","cli","test2json","validator"}
            and set(cfg["serena_preparation_tools"])=={"uv","uvx","python"},"explicit executable roles required")
    require(set(cfg["canonical_tools"]) in ({"powershell","netstat","netsh","conhost"},
            {"powershell","netstat","netsh","conhost","wmic"}),"native control tool roles differ")
    require(set(cfg["product"])=={"inputs","build_plan","bundle_root","fixture","compiler_resource"}
            and set(cfg["native_product"])=={"inputs","build_plan","bundle_root","fixture"},
            "separate marked CLI and unmarked tagged native Product operands required")
    require(set(cfg["acceptance"])=={"migration_roots","canonical_roots","api_stderr_roots","cli_stderr_extra","migration_fixture"}
            and cfg["acceptance"]["migration_fixture"] is None,
            "ordinary original migration roots are required; no private replacement protocol")
    for key,count in (("migration_roots",14),("canonical_roots",2),("api_stderr_roots",3),("cli_stderr_extra",3)):
        names=cfg["acceptance"][key]
        require(isinstance(names,list) and len(names)==count and len(set(names))==count
                and all(isinstance(name,str) and re.fullmatch("Test[A-Za-z0-9_]+",name) for name in names),
                "exact mandatory root cardinality differs: "+key)

    require(cfg["cli_owner_protocol"] == "literal-foreground-cli-run-v1", "unexpected foreground CLI contract")
    all_pins=[cfg["source_context"],cfg["source_snapshot"],cfg["product_snapshot"],
              cfg["guard"],cfg["windows_job"],cfg["cache_source"],cfg["cache_parent"],cfg["producer_receiving"],cfg["helper_applicability"],cfg["product_receiving"],
              cfg["serena_tool_materialization"],cfg["serena_tool_receiving"],
              *cfg["tools"].values(),*cfg["controllers"].values(),*cfg["canonical_tools"].values(),
              *cfg["serena_preparation_tools"].values(),*cfg["closed_producer_receipts"],
              *cfg["native_compiler"].values()]
    for role in ("product","native_product"):
        all_pins += [cfg[role][key] for key in ("inputs","build_plan","fixture")]
        ordinary(cfg[role]["bundle_root"],True)
    all_pins.append(cfg["product"]["compiler_resource"])
    if command_product_pins is not None:
        all_pins += command_product_pins(cfg)
    require(isinstance(cfg["input_files"],dict),"explicit auxiliary input map required")
    all_pins += [{"path":path,"sha256":digest} for path,digest in cfg["input_files"].items()]
    for row in all_pins:pin(row)
    snapshot=read(cfg["source_snapshot"])
    product_snapshot=read(cfg["product_snapshot"])
    require(set(snapshot)=={"head","files"} and snapshot["head"]==SOURCE_COMMIT
            and len(snapshot["files"])==SOURCE_FILE_COUNT
            and product_snapshot.get("schema")=="reused-graphify-source-snapshot-v1"
            and {p:row["sha256"] for p,row in product_snapshot["files"].items()}==snapshot["files"],
            "complete exact TestSource and marked Product source maps must agree")
    env=cfg["environment"]
    require(isinstance(env,dict) and all(isinstance(k,str) and isinstance(v,str) and "\0" not in k+v for k,v in env.items())
            and len({k.upper() for k in env})==len(env),"explicit unambiguous environment required")
    require(all(key in env for key in ("SystemRoot","WINDIR","COMSPEC","PATH","PATHEXT","ProgramFiles","ProgramFiles(x86)"))
            and not any(k.upper().startswith(("MCPHUB_","PYTHON")) or k.upper() in
                        ("SERENA_HOME","TEST_TELEMETRY_DIR","GIT_ALLOW_PROTOCOL") for k in env),
            "explicit Windows baseline without ambient opt-ins or an empty Git allow-list required")
    require(env["ProgramFiles"]==r"C:\Program Files" and env["ProgramFiles(x86)"]==r"C:\Program Files (x86)",
            "actual received Program Files operands differ")
    require(str(Path(cfg["canonical_tools"]["powershell"]["path"]).parent).lower()
            in [p.lower() for p in env["PATH"].split(";")],"qualified Windows PowerShell must be on PATH")
