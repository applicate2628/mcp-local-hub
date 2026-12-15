import argparse,hashlib,json,pathlib,statistics
parser=argparse.ArgumentParser(description="Extract one historical, closed comparison; requires its real original records and bound paths.")
parser.add_argument("--comparison-root",required=True)
parser.add_argument("--preparation-root",required=True)
args=parser.parse_args()
root=pathlib.Path(args.comparison_root)
prep=pathlib.Path(args.preparation_root)
head="763bb047bd0bfff442351b95b9f13a0a52ce273c"
tree="b8439c84116029526c000fb2b897a32ffc963d9d"
expected={
"01-go":("ed7d6429cd6ffaa0aa4530b7227151dd3b5b183c4d73f75f25e04528e53626fd","c620ec211f5d34586c0ad0b067df00d0e459ee0771f39f458416402c59c63237","b470fbb9df091cf4476d0ccd2473bcacf39281ed2a82243e0dbe6b0b1debd9fb","0d61dbfdd2ad447295a9477f73034392d53da1c1386d718e589c15f7fdb0cf2b"),
"02-rust":("2c2a6af56b24582c7e24c36614ba65fbaf198b28b06dbcea83021688ee24f85a","e5de68491dc83314dd5088e51d01a65e6fef22f2dd1e862906ab70f9a46a9085","7b2f7f921f4cc6812691b0fad3f15dc17f7563b9a60c90775661031a9f463074","62fe9a7405fc509683d66af6f745b731caae1e69a2cc893cd780d721c218793b"),
"03-rust":("5619bb7c72c5a2a580a09e221e964c267dc3fcb60e6208dcc54a5b57124eda47","cdf8f1e163bb4e19d9379a56d8e2c0ce5bccf72a9c794cc583d390614d6a2173","80000762b968f678a0fef3ed7ec52c143190939460a8812b384fabb9d056d6c5","a7a7d202d8182366744616b3367020889d3a386d9649980946b5eacf66caee71"),
"04-go":("e6c7a0ed855d767ead6bbd4d6dd1137f531dc55f00b9deb7e6b75ac4611e3735","631b230e79a939fc28a948829685bd20a262c3b50341bc817fb0d77a4a03ea27","d9450b0902a82c50410da8b9c263e393beec76a945f41a6a707bac49017011aa","6089f6831b3690fe6eaa20204f6a7f9d513f0bfd9e8b9aab48f848af5a1ec5bb")}
def sha(p): return hashlib.sha256(pathlib.Path(p).read_bytes()).hexdigest()
def load(p,h=None):
    if h is not None: assert sha(p)==h, str(p)
    return json.loads(pathlib.Path(p).read_bytes())
projection=load(prep/"samples-preview1"/"inspect-samples.stdout.txt","005e8407ada93324b2ac8a7bbf2664d16bbc05987d843972a02e1fff727f2bee")
pins=projection["inputs"]
assert len(pins)==10
for p,h in pins.items(): assert sha(p)==h,p
assert sha(prep/"prepare.py")=="8b626c7d73b96ff779285013687f70cf861e8595e9f064c3de798f88fa20ef7c"
assert sha(prep/"README.md")=="6f06e05abf3cf19995df74d0c0729650d1dc4bf850f65645341b92c7d6ef78f1"
reuse=load(root/"reuse-inputs.json","76219b2a146f481802d9a296216025a2cbf69382eb11d335cfce42d1c09ca61a")
build=load(root/"build"/"receipt.json","bd46289e5253e3113c8c843ab01b8f817becc971631097674ea19c996500fc1a")
assert build["status"]=="PASS" and build["config_sha256"]=="ac2c4f6bbc93056b2d79b8d25e3f5572a4282b60fd2f7ecc88d6b3ad3ebb1e17"
names=("healthy-after-canceled-observers","final-reply","lifetime-cancel")
runs=[];zeros=[]
for name,(cfgsha,receiptsha,outersha,stdoutsha) in expected.items():
    folder=root/name
    cfg=load(root/(name+".json"),cfgsha)
    outer=load(folder/"root-receiving.json",outersha)
    assert outer["controller_exit_code"]==0 and outer["original_controller_reaped"] and outer["controller_capture_handles_closed"]
    assert outer["receipt_sha256"]==receiptsha
    receipt=load(folder/"receipt.json",receiptsha)
    assert receipt["status"]=="PASS" and receipt["config_sha256"]==cfgsha
    assert cfg["head"]==head and len(receipt["commands"])==4 and len(receipt["step_inputs"])==3
    for item in receipt["step_inputs"]: assert item["files"]==pins
    captures=[]
    for command in receipt["commands"]:
        assert command["command_success"] and command["exit_code"]==0
        assert all(command["native"][k] for k in ("direct_reaped","active_zero","handles_closed"))
        assert command["original_readers_joined"] and command["completion_receiving"]["lifecycle_state"]=="CLOSED" and command["quiescence_state"]=="complete"
        for stream in ("stdout","stderr"):
            p=pathlib.Path(command[stream]); io=command["io"][stream]
            assert sha(p)==command[stream+"_sha256"] and p.stat().st_size==io["bytes_stored"]==io["bytes_seen"]
            assert all(io[k] for k in ("worker_complete","eof","capture_close_returned","pipe_close_returned"))
            captures.append(dict(name=p.name,sha256=sha(p),bytes=io["bytes_stored"]))
    p=folder/"original-host.stdout.txt"
    assert sha(p)==stdoutsha
    lines=p.read_text(encoding="utf-8").splitlines()
    def report(prefix):
        found=[json.loads(x[len(prefix):]) for x in lines if x.startswith(prefix)]
        assert len(found)==1
        return found[0]
    r=report("RUST_ADOPTION_RECEIPT ")
    k=report("RUST_ADOPTION_CLOCK_DIAGNOSTIC ")
    arm="rust" if "rust" in name else "go"
    assert r["source_commit"]==k["source_commit"]==head and r["arm"]==k["arm"]==arm
    assert r["schema"]=="rust-real-stdio-consumer-v2" and k["schema"]=="rust-real-stdio-consumer-clock-diagnostic-v2"
    assert r["case_count"]==len(r["cases"])==len(k["cases"])==3 and r["rpc_count"]==66
    assert r["helper_sha256"]==k["helper_sha256"]=="d34e795816c71d849ad7db0d271547d6be019fec549732dbca1a306249c8a677"
    assert r["comparison_dll_sha256"]==("ae0499e2506da9d5cdf2b8fcbe74a72fa6a71e98995b6974985d629774a48859" if arm=="rust" else "")
    assert not r["runtime_launch_overrides_used"] and not r["performance_improvement_asserted"]
    assert k["qpc_query_failures"]==0 and k["qpc_frequency_hz"]==10000000
    assert not any(k[x] for x in ("clock_quantum_asserted","historical_cause_proved","overhead_subtracted"))
    assert k["read_costs"]["samples_per_kind"]==32
    for field in ("qpc_pairs","go_now_since","go_origin_since"): assert len(k["read_costs"][field])==32
    for i,(c,q) in enumerate(zip(r["cases"],k["cases"])):
        assert c["name"]==q["name"]==names[i] and c["rpc_count"]==q["rpc_count"]==(64 if i==0 else 1)
        assert all(c[x] for x in ("complete","handles_closed","same_original_owner","same_terminal_receipt","same_stop_deadline","received_before_stop_deadline"))
        assert (c["files_closed"],c["owned_completion_signals_received"],c["final_active"])==(6,8,0)
        ident=c["original_identity"]
        assert ident["Known"] and ident["PID"]>0 and isinstance(ident["NativeBirthFILETIME"],int) and ident["NativeBirthFILETIME"]>0
        assert c["original_exit_code"]==(0 if i==1 else 1) and c["primary_canceled"]==(i==2)
        for flag in ("go_job_selected","members_exited","accounting_known"): assert c[flag]==(arm=="go")
        assert c["original_job_exited"]==(arm=="rust") and c["comparison_dll_sha256"]==r["comparison_dll_sha256"]
        for field in ("start_ns","rpc_ns","stop_ns","verified_stop_ns","case_ns"): assert isinstance(c[field],int) and c[field]>=0
        assert c["verified_stop_ns"]>=c["stop_ns"] and q["rpc_ns"]==c["rpc_ns"]
        assert q["qpc_before"]["ok"] and q["qpc_after"]["ok"] and q["qpc_after"]["ticks"]>=q["qpc_before"]["ticks"]
        assert q["go_origin_after_ns"]>=q["go_origin_before_ns"]
        if c["rpc_ns"]==0:
            ticks=q["qpc_after"]["ticks"]-q["qpc_before"]["ticks"]
            assert ticks>0
            zeros.append(dict(run=name,scenario=i+1,qpc_ticks=ticks,qpc_us=ticks/10,go_outer_ns=q["go_origin_after_ns"]-q["go_origin_before_ns"]))
    runs.append(dict(name=name,config=cfg,config_sha256=cfgsha,controller=dict(receipt_sha256=receiptsha,root_receiving_sha256=outersha,status="PASS",exit=0,closed_commands=4,verified_captures=8,captures=captures),report=r,clock=k))
medians=[]
for i in range(3):
    for arm in ("go","rust"):
        cs=[run["report"]["cases"][i] for run in runs if run["report"]["arm"]==arm]
        medians.append(dict(scenario=i+1,arm=arm,**{field:statistics.median(c[field] for c in cs) for field in ("start_ns","rpc_ns","stop_ns","verified_stop_ns","case_ns")}))
result=dict(
 schema="current-c-process-comparison-v1",
 source=dict(commit=head,tree=tree,repository="applicate2628/mcp-local-hub"),
 recipe=dict(commit="c50437daaf272405ab312833dd88c86fe8cd2e1e",path="docs/modernization/verification/github-preservation-20261214/reader-checks/prepare.py",sha256=sha(prep/"prepare.py"),process_commit=head,full_rebuild_includes=["comparison-root-wait DLL","fixed echo/final child","Go host","Rust-arm Go host"],local_archive_required=False),
 scope=dict(status="PASS",run_order=list(expected),scenarios=12,rpc=264,closed_original_commands=16,verified_captures=32,full_go_acceptance=False,product_adoption=False,performance_improvement_asserted=False,clock_quantum_asserted=False,historical_zero_cause_proved=False),
 build=dict(config_sha256=build["config_sha256"],receipt_sha256=sha(root/"build"/"receipt.json"),root_receiving_sha256=sha(root/"build"/"root-receiving.json"),status="PASS",closed_commands=5,verified_captures=10,compiled_current_hosts=["go","rust"],inputs_sha256=sha(root/"build-inputs.json"),input_files_per_step=3792,step_maps=4),
 reuse=reuse,
 accepted_sample_inputs=pins,
 runs=runs,
 summary=dict(median_unit="ns",median_rule="arithmetic mean of the two runs for each arm and scenario; zeros retained",medians=medians,qpc_frequency_hz=10000000,qpc_zero_rpc_intervals=zeros),
 interpretation=dict(identity_integer_format="NativeBirthFILETIME is an exact JSON integer; consumers must preserve integers larger than 2^53",qpc_interval="Includes clock reads around the RPC interval; no overhead subtraction",current_zeros_explain_historical_zeros=False,unchanged_rust_and_reader_evidence="Historical 77 owner, 23 FFI Rust, 57/86 Go FFI, 22 Reader tests remain scoped to unchanged implementations; they were not rerun here",remaining=["Complete default and tagged Go acceptance on current C and Reader","Genuine metadata API failure on an ordinary retained file","Genuine FreeLibrary FALSE and its reference-count/combined-failure effects","Product-level Rust substitution and Reader contract differences"]))
text=json.dumps(result,ensure_ascii=False,indent=2)+"\n"
assert json.loads(text)["runs"]==runs
out=prep/"process-current.json"
assert not out.exists()
out.write_text(text,encoding="utf-8",newline="\n")
readme=(prep/"README.md").read_text(encoding="utf-8")
old="Для текущей композиции подготовлен отдельный повтор Go, Rust, Rust, Go; он ещё не запущен."
new="Отдельный повтор Go, Rust, Rust, Go на текущем C завершён успешно: 12 сценариев и 264 RPC. Его полные результаты и границы применимости приведены в [текущем срезе](#current)."
assert readme.count(old)==1
readme=readme.replace(old,new)
readme=readme.replace("[Сравнение](#comparison) ·","[Сравнение](#comparison) · [Текущий C](#current) ·",1)
readme=readme.replace("# C и Reader, локальные проверки Windows 14 декабря 2026 года","# C и Reader, проверки Windows",1)
section="""
<a id="current"></a>
## Текущий C: повтор после изменения владельца Go

На коммите `763bb047bd0bfff442351b95b9f13a0a52ce273c` завершены четыре отдельных запуска в порядке Go, Rust, Rust, Go. [Полная запись](process-current.json) сохраняет все 12 исходных сценариев, 264 RPC, идентичности процессов, интервалы, отсчёты QPC, пары калибровки и переходы часов. Каждый следующий запуск начинался после подтверждённого завершения предыдущего. Приняты 16 исходных команд и 32 потока вывода; все команды завершились успешно, исходные процессы получены, Job опустел, дескрипторы и читатели закрыты. SHA-256 конфигураций, протоколов и потоков включены в запись. Это отдельная адресная приёмка сравнения; две полные команды Go для текущих C и Reader ещё не завершены.

Во всех 12 сценариях проверены корректные HTTP 200 и JSON-RPC ответы, известная исходная идентичность процесса, шесть закрытых файлов, восемь сигналов завершения и отсутствие активных процессов. Повторная остановка возвращает тот же результат от того же владельца и сохраняет исходный срок. Коды дочернего процесса — 1, 0, 1; отмена основного контекста ожидается только в третьем сценарии. Вариант Go подтвердил завершение членов Job и известный учёт; Rust — завершение исходного Job. Все четыре ведущих тестовых процесса вернули 0.

Для этого среза пересобраны обе ведущие программы с текущим исходником Go. Неизменные DLL и фиксированный дочерний файл `echo`/`final` повторно использованы после сверки 17 входных файлов композиции Rust и исходника дочернего файла с принятыми закрытыми сборками. Происхождение, контрольные суммы, точная среда и команды сохранены в `reuse`, `build` и `runs` [записи](process-current.json). Полный [рецепт](#repeat) умеет заново собрать DLL, дочерний файл и обе ведущие программы из GitHub. Старые локальные каталоги и архивы для продолжения не нужны. Полный цикл пересборки всех четырёх образов в текущем срезе отдельно не повторялся.

**Таблица 5.** Медианы текущего C в миллисекундах. Правило и границы измерений те же, что в [таблице 1](#comparison); для двух запусков берётся полусумма, нулевые значения сохранены. `verified_stop_ns` совпал с `stop_ns` во всех 12 случаях.

| Сценарий | Владелец | Старт | Запросы | Остановка | Весь сценарий |
| --- | --- | ---: | ---: | ---: | ---: |
"""
for row in medians:
    section+="| {} | {} | {} | {} | {} | {} |\n".format(row["scenario"],"Go" if row["arm"]=="go" else "Rust",*(format(row[k]/1e6,".5f") for k in ("start_ns","rpc_ns","stop_ns","case_ns")))
section+="""
Только два повтора на вариант не устанавливают преимущество для Product. Нагрузку машины и файловый кеш не изолировали. Эти медианы нельзя смешивать с числами исторического коммита в таблице 1.

**Таблица 6.** Все шесть текущих нулевых интервалов RPC. Они получены в сценариях с одним запросом; внешние отсчёты Go также совпали. QPC зафиксировал положительные интервалы. Частота QPC — 10 000 000 Гц; один такт равен 0,1 мкс.

| Запуск | Сценарий | Такты QPC | Интервал QPC, мкс |
| --- | ---: | ---: | ---: |
"""
for row in zeros: section+="| {} | {} | {} | {:.1f} |\n".format(row["run"],row["scenario"],row["qpc_ticks"],row["qpc_us"])
section+="""
Все запросы к QPC завершились успешно. В каждом процессе сохранены 32 пары непосредственных чтений QPC, 32 измерения `time.Now`/`time.Since`, 32 отсчёта от начала и диагностические переходы. Накладные расходы не вычитались. Нулевое значение Go не означает отсутствие выполненного запроса или нулевую физическую длительность. Точный шаг часов и причина семи исторических нулей этим опытом не установлены.

Числа `NativeBirthFILETIME` в JSON сохранены как точные целые, без преобразования через число с плавающей точкой. При чтении этой записи нужно сохранять целые больше 2^53. Текущий результат не снимает [ограничений Reader и выгрузки библиотеки](#substitution) и не объявляет Rust основным путём Product.

"""
marker='<a id="clocks"></a>'
assert readme.count(marker)==1
readme=readme.replace(marker,section+marker)
target=prep/"README-current.md"
assert not target.exists()
target.write_text(readme,encoding="utf-8",newline="\n")
print(json.dumps(dict(status="PASS",source=head,scenarios=12,rpc=264,closed_commands=16,verified_captures=32,zero_rpc_cases=zeros,files=[dict(path=str(p),sha256=sha(p),bytes=p.stat().st_size) for p in (out,target)]),ensure_ascii=False))
