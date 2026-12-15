# Аудит конвейера B: CLI, Serena и полная регрессия

> **Датированный снимок, сохранённый в `271347ed`.** Факты и исходные ограничения ниже сохранены; формулировки «следующий шаг» относятся к тому срезу. Оперативная очередь заменена [текущим разделом единого плана](../../../../.plans/2026-11/open-pr-integration-20261117.md) и [повторным аудитом](../plan-reaudit-20261201/README.md). Ремонт ссылок #623, публикация #660 R2 и Runtime13 metadata binding уже учтены там как выполненные в своих пределах. Этот отчёт не назначает их повторно.


Дата: 2026-12-01, финальная сверка bytes в 17:42:32 UTC. Исполнитель: `/root/pipeline_audit`, независимый неавторский аудит. Сначала чтение GitHub и переданных Root выдержек; затем Root отдельно поручил ограниченный поиск на Wave и разрешил закончить существующий DATA-приём уже закрытого Producer19. Сборки, тесты, модели, установка, новые среды, публикация и действия с PR не выполнялись. Actual execution path: ChatGPT collaboration subagent; requested/resolved provider and runtime model/profile not exposed by the task runtime. Parent `/root` retains integration and final acceptance.

## Содержание

1. [Основной вывод и границы доказательств](#1-основной-вывод-и-границы-доказательств)
2. [Обязательные команды и наблюдения](#2-обязательные-команды-и-наблюдения)
3. [Владельцы и контракты в текущем коде](#3-владельцы-и-контракты-в-текущем-коде)
4. [Приём Producer19 без повторной сборки](#4-приём-producer19-без-повторной-сборки)
5. [Что переиспользовать и что не дублировать](#5-что-переиспользовать-и-что-не-дублировать)
6. [Минимальный остаток](#6-минимальный-остаток)
7. [Источники и обозначения](#7-источники-и-обозначения)

## 1. Основной вывод и границы доказательств

**Identity gap RESOLVED; Producer19 compiled DATA ACCEPTED.** Пользовательский `1553fef5` найден как private Source20, его успешный Producer19 и исходные CLOSED receipts обнаружены и проверены. Все 12 команд имеют exit 0, полный original native/I/O closure и неизменённые входы. Существующий DATA receiver принял фактические шесть helper images и два комплекта Product; 28 DATA файлов переданы, их live bytes/hashes проверены без расхождений. В прочитанной публичной части конвейера нового подтверждённого дефекта продукта не установлено. Пересборка и повтор истории 717 не нужны. Полные regression/runtime criteria ещё не приняты.

**Таблица 1 — Проверенная область.**

| Область | Факт чтения | Что этим не установлено |
|---|---|---|
| Публичный #666 | `15bd59a7cd2f0a5a4495215eb8f5dcf3c20a54d4`, Draft/open; 23 commits, 76 changed files; merge base с #664 — `f78059f582ea0bef8f2b1cd2adc89c18ff0cac82` | Приём локального `1553fef5` |
| Публичный #664 | `072e1259c7a9ab580ec549f968040c8454dcc0be`, Draft/open; шесть commits после общего предка имеют документальную область | Готовность к merge; merge запрещён |
| Private Source20 `1553fef5` | Exact Git object найден в существующей private object database рабочего каталога `mcp-product-rust-custody-retry-20261119`: commit `1553fef5f448eb6ed3df92395f9f040339e985ca`, tree `35f32284d143c508bcf2eb132bb9705286f68c46`; после `db5a70f0` три commits / девять файлов, +299/−56. GitHub 422 остаётся фактом только публичной доступности | Native full/runtime ещё требуют исполнения либо приёма соответствующего existing результата |
| Успешный Producer19 Source20 | Original outer PID5896 exit0/wait/disposed; parent PID6280 PASS, physical_complete, streams closed; 12/12 command exit0/CLOSED, 24 native I/O captures; все24 maps по4933 pins совпали с plan. DATA receiver PASS/CLOSED: 6 helpers, 2 Product×3files, 4893 source files; live export28/28 hashes MATCH | `COMPILED_INPUT_DATA_ONLY`; полная регрессия, native runtime/Serena и отрицательный контроль этим не исполнены |
| Source17 | Публичная заметка связывает `0e7abb4f…` с 27 roots/22 subtests в двух непересекающихся адресных выборках и отдельным отрицательным oracle | Две полные команды, 14 native Serena roots и исполняемый Product не приняты этой заметкой |
| Новый host CST receipt | Root передал `root-host-cst-original-receiving-20261201.json`: `db5a70f0e370c5704942451cfe7b84d9fc1c352e`, tree `b0f6ba700c7d2f17a9d9c611ca0eee307e6878af`; один native root PASS, 0 SKIP/FAIL, 4893 source files before/after; 6 commands CLOSED, 12 captures/joins | Это не приём `1553fef5`, не полный B и не переоценка guest runtime12 FAIL |
| Другой Source19 в continuation-v34 | На 16:30:52Z source `b44453d4dd74bf25e513eb1ec527a9aab6709d82`: producer 117236 FAIL, первые 10 commands CLOSED, command11 CreateProcessW failure before child, remaining 3 NOT_RUN; PS5.1 follow-up 118716 тоже FAIL/CLOSED до body build.ps1 | Этот cohort нельзя назвать успешным Producer19 из пользовательского сообщения |
| Поздняя ветка #671 | Root передал `wave_plan_partial.txt`, строки 111–129: d4/v4 whole suites FAIL; oneAPI/self-heal/CMake имеют отдельные подготовленные исправления | Эти работы не заменяют Source19/#666 и не являются поводом дублировать их |

Связь версий: обратное сравнение #666→#664 показывает шесть новых commits с сообщениями `docs…`; список новых путей относится к `.plans/` и `docs/`. Само отставание #666 от документального head #664 не создаёт причины пересобирать Product. Изменение реального кодового delta, инструментов или значимых входов оценивается отдельно.

Документальная проблема: публичный план на #664 начинается текущим заголовком Source12 и `ac5fc23b…` (`.plans/2026-11/open-pr-integration-20261117.md:2–18`), тогда как #666 уже `15bd59a7…`. Ниже одновременно сохранены более поздние и исторические статусы. Если читать верх как действующий маршрут, можно повторно запускать снятые проверки. Минимальное исправление — один однозначный текущий блок с Source19, полученными результатами, живым остатком и ссылками на исторические области. Не создавать ещё одну конкурирующую ведомость и не стирать исходные FAIL/UNKNOWN.

## 2. Обязательные команды и наблюдения

Корневой `AGENTS.md:18–31` задаёт две команды дословно [1]:

```sh
go build ./... && go vet ./... && go test -count=1 -timeout 5m ./...
go test -tags=test_state_path_env -count=1 -timeout 5m ./internal/api/ ./internal/cli/
```

Лимит `5m` относится к Go-пакету; более длинный срок внешнего владельца не меняет его. Изолированные корни состояния и реальные параметры `GOFLAGS`, инструментов, источника и адаптера исполнения — существенная часть входов. У опубликованного исторического runtime7 точные строки сохраняются в `driver_successor.py:45–46`, `phase_argv` получателя — строки 398–400. Его `GOFLAGS` добавляет `-json`, `-p=1`, соответствующие linker flags и `-exec` для наблюдаемого владельца (`driver_successor.py:61–83`). Этот runtime7 привязан к прежнему Source `a81628ec…`; его нельзя выдать за текущий Source19 driver [4].

**44 — это 22 обязательных наблюдения в каждом из двух режимов; это не весь обязательный набор тестов.** Получатель требует ровно один `run` и `pass` для каждого из этих 22 (`receive_full_final_closed.py:726–737`). Сводный exit 0 или `SKIP` одного из них не заменяет наблюдение.

**Таблица 2 — Все 22 имени на режим.**

| № | Группа | Точное имя |
|---:|---|---|
| 1 | CLI migration | `TestMigrateSerena_CatalogDynamicPool_RuntimeLegacyMissing_Proceeds` |
| 2 | CLI migration | `TestMigrateSerena_CallsInstallParsedManifest_NotDiskWrite` |
| 3 | CLI migration | `TestMigrateSerena_DrivesSupervisorRestart` |
| 4 | CLI migration | `TestMigrateSerena_NilSpecRowsHealedBeforeSpawn` |
| 5 | CLI migration | `TestMigrateSerena_LiveSupervisor_ReapClearsTheGateBeforeWrite` |
| 6 | CLI migration | `TestMigrateSerena_StartFailureAfterIntentCommit_DoesNotRollBackRegistry` |
| 7 | CLI migration | `TestMigrateSerena_PostCommitReconcileReadyTimeout_ExitsZeroWithWarning` |
| 8 | CLI migration | `TestMigrateSerena_PostCommitTimeoutSupervisorNotAlive_FailsLoud` |
| 9 | CLI migration | `TestMigrateSerena_NoRunningSupervisor_SkipsReap_WritesAndStarts` |
| 10 | CLI migration | `TestMigrateSerena_ConcurrentRegisterInWindow_AppearsInCommittedIntent` |
| 11 | CLI migration | `TestMigrateSerena_EmptyFirstSnapshot_WorkspaceRegisteredInWindow_RecomputesStart` |
| 12 | CLI migration | `TestMigrateSerena_AlreadyMigrated_RegistryDrift_RefansOut` |
| 13 | CLI migration | `TestMigrateSerena_EmptyFirstSnapshot_SupervisorRunning_LateReapClearsGate` |
| 14 | CLI migration | `TestMigrateSerena_Interlock_BlocksConcurrentSupervisorStartInWindow` |
| 15 | CLI canonical | `TestCanonicalGUIRuntimeRecoveryNativeIndependentReplay` |
| 16 | CLI canonical | `TestCanonicalSuccessorNativeControlRetainsOriginalFiles` |
| 17 | API stderr | `TestRotateSupervisorStderrSinkIfOversize_AtBoundary` |
| 18 | API stderr | `TestRotateSupervisorStderrSinkIfOversize_ReplacesExistingBackup` |
| 19 | API stderr | `TestSupervisorStderrSinkOversize_MatchesRotationThreshold` |
| 20 | CLI stderr | `TestSupervisorStderrSink_CapturesRuntimePanic` |
| 21 | CLI stderr | `TestSupervisorStderrSink_CapturesMainGoroutinePanic` |
| 22 | CLI stderr | `TestSupervisorStderrSink_RecordsErrorExit` |

Источник списка: `driver_successor.py:27–51` [4]. В public #666 все 14 migration roots используют `seedNativeSerenaManifest` (`migrate_serena_test.go:770,943,1296,1551,1653,2040,2112,2260,2435,2497,2712,2811,3212,3426`).

Сверх таблицы 2 существующий получатель требует PASS следующих специально квалифицируемых тестов (`receive_full_final_closed.py:401–415`):

- В default `internal/process`: `TestJob_BreakawayEnabledDescendantEscapesClose`; `TestJobInformationTransportPreparationBoundary`; его child `…/real-native-typed-gc-and-creator`.
- В API обоих режимов: `TestSecretsInit_RecoveryNamespaceBoundary`, `TestSecretsInit_RecoveryNamespaceRetainedDirectory`, `TestSecretsInit_RecoveryNamespaceFailurePaths`, `TestSupervisorPeerStrictControlConnections`.
- В tagged API дополнительно `TestAttachExisting_PublicCLIReceiving`.
- В CLI обоих режимов дополнительно `TestRunV5UpgradeWindows_UnreadableIntentAbortsUpgrade`, `TestWindowsProductPreflightOriginalEntrySet`.

Это уже существующие требования принимающего конвейера, а не предлагаемые новые дополнительные проверки. Перед текущим full достаточно подтвердить, что Source19 receiver сохраняет их действующие инварианты; не нужно возвращать исторические номера и отсутствующие старые артефакты в качестве новых блокеров.

Полнота ledger: receiver проверяет не только счетчики PASS. Он сопоставляет фактический inventory с верхними roots, наличие start/terminal каждого теста, дубликаты start/terminal, пакетные terminal, неожиданные roots и обязательные pass (`receive_full_final_closed.py:353–395`). Следовательно, «44 PASS» при оборванном остальном пакете недостаточно, как и один package PASS при пропущенных обязательных roots.

## 3. Владельцы и контракты в текущем коде

### 3.1 CLI TestMain и безопасность изоляции

`internal/cli/settings_registry_test.go:297–403` сначала классифицирует точный helper argv/env, отказывает exit 3 при некорректном dispatch и запускает завершающиеся child-helper до создания package-owned root. Stateful secrets helper использует уже созданный корень вызывающего (`:389–403, 636–642`); сам пакет не должен выделять потерянный root для процесса, вызывающего `os.Exit`.

Обычная ветка устанавливает безопасный spawn, изоляцию IPC, root состояния, общий sandbox клиентов и аудит путей (`:433–513`). После `m.Run` она проверяет escapes и ошибку cleanup (`:515–530`). `childStateEnv` и `test_state_path_env` вместе обслуживают дочерние исполняемые файлы (`internal/cli/subprocess_state_isolation_test.go:84–119`): in-memory override одного тестового процесса сам по себе не изолирует новый Product-процесс. Наличие тега, env и квалифицированного исполняемого образа должно соответствовать роли; заменять ordinary Product на простой `go build` нельзя [1, 2].

### 3.2 Serena: реальная подготовка имеет отдельного владельца

`internal/cli/migrate_serena_test.go:394–410` меняет известный manifest fixture `command: go` на `uvx`, сохраняя полный/короткий префикс. Это подготовка входных данных, а не подмена нативной установки. Корни из таблицы 2 по-прежнему вызывают реальную подготовку.

`serena_preparation_assembly.go:21–78` связывает scope tasks, policy/deadline, bootstrap declarations, тот же resolver и одинаковую build projection всех tasks. Отсутствие `SYSTEMROOT`, `WINDIR`, `COMSPEC`, `PATH` дает `SERENA_BUILD_BOOTSTRAP_DECLARATION_MISSING` до effects (`:39–46`). `serena_build_environment_source.go:124–205` задаёт ключи и квалифицирует реальные OS directory, command и каждую PATH directory. WSL caller-only или missing-bootstrap PASS/FAIL не является Windows native nonempty cutover; это соответствует свежему local-plan сообщению Root. Уже диагностированный PATH missing-directory угол не предлагается вновь чинить до функционального gate.

`serena_unpublished_qualification.go:40–116` принимает исходный endpoint producer, закрывает reservation, запускает HTTP host, квалифицирует MCP-протокол и принимает закрытие; defer получает оригинальный terminal, I/O и native settlement. `serena_prepared_qualification.go:131–224` не принимает один exit 0: нужны original host, полный native settlement, original I/O receipt, отсутствие drift exit identity, original protocol и реальная хронология закрытия. Допустимы natural success либо квалифицированный owned stop после протокола. Закрытие owned resources выполняется только на принятом original closure (`:179–185`). Поэтому Producer build PASS, Serena protocol PASS и последующая runtime publication — разные доказательства разных владельцев.

### 3.3 Три CLI stderr-сценария действительно различаются

`supervisor_death_forensics_test.go:452–485` запускает настоящий child с runtime panic и проверяет файл, traceback, banner и PID. Второй сценарий (`:502–545`) воспроизводит panic в горутине с deferred release и проверяет сохранённый recover/repanic и отсутствие traceback в исходном stderr. Это разные failure schedules, не дубликат.

Третий (`:556–580`) проверяет error-return marker и освобождение sink. На неренаправляемом stderr он **SKIP** (`:559–562`). Значит, обычный `go test` exit 0 способен оставить именно этот обязательный сценарий непроверенным. Существующий receiver таблицы 2 правильно требует `pass`; нужно сохранить эту проверку и фактическое окружение потоков, не удалять SKIP условие или присваивать SKIP=PASS.

### 3.4 CST с настоящим native toolchain

`internal/daemon/cst_direct_frontend_e2e_windows_test.go:36–54` вызывает проектный `build_test_frontend.ps1`, после чего запускает полученный native frontend и сверяет 32 bytes capability, прошедшие локальный pipe, с enroll request (`:87–114`).

Скрипт `servers/electromagnetics-mcp/native/cst-runtime/build_test_frontend.ps1:5–63` находит установленный Visual C++ x64 через `vswhere`, MSVC и Windows SDK; строки 73–76 запускают реальные `cl.exe` и `link.exe`. Флаг `/TC` компилирует C-исходник; это использование Visual C++ toolchain, а не C++-языкового источника. Тест не запускает лицензионный CST и не доказывает установленную пользовательскую интеграцию CST.

Этот тест входит в Windows default `./...`. Его отдельный повтор перед полным прогоном избыточен при неизменённых соответствующих входах и уже достаточном доказательстве; недостающий настоящий native PASS можно получить внутри обязательного full. Опубликованный Stage70 имеет исторический scoped PASS на Source13 (`acceptance-producer8-runtime-v5-20261129/README.md:54–56`). **Более свежая квитанция Root уже получена в этом аудите:** `latest_continuations_reads.json`, content[3], original path `functional-route-20261126/b-source19-cst-host-20261201-root-v1/root-host-cst-original-receiving-20261201.json`. Она связывает actual event `2026-12-01T12:02:10.4930289+03:00` (=09:02:10Z) с `db5a70f0…`, MSVC `14.52.37025`, SDK `10.0.26100.0`, неизменными исходником/compiler/header inputs, 1 run / 1 PASS / 0 SKIP. Root receipt original `60035 B / 0a2236fb0d8206bc55da85e57f148e483309ea66cd79b86d0baba314d34db3cd`; 6 commands closed, 12 captures/joins. Не повторять эту же принятую проверку. Для другого candidate нужно только установить соответствие существенных source/toolchain inputs и область уже имеющегося полного прогона, не объявлять отсутствующим сам CST-результат.

## 4. Приём Producer19 без повторной сборки

**Обновление: исходная связность установлена прямым чтением Wave.** Реальные каталоги имеют имена `local-work-root/cache-acceptance-20261126` и `local-work-root/mcp-acceptance-rebuild-20261127-v1`; вариант без дефисов из раннего handoff отсутствует. Source20 chain: `db5a70f0… → 5082fe60… → a2f92d69… → 1553fef5…`. Полные commit/tree и delta получены через read-only Git. Source20 здесь — имя найденного маршрута, не переименование отдельного Source19 `b444`.

Оригиналы получены из `local-work-root/source17-sandbox-profile-probe-20261130-v1\results-runtime11-v1\source20-producer19-native-control-v1`. Live SHA-256 совпали с export index: `execution.json` 21,232,219 B / `034c97d373642dd38c0fe0d350513109cfa6ef8895488cd82b01cce8f2c57972`; `parent.json` 1,474 B / `d3b68bd170e8845672ace57e407ded7a7bc7ac5b90162883e9657eb915bccc51`; outer 384 B / `8629e10f28ea674fa250da032a4132a3d29eb5b0c6258f16a8c2072acbe9855c`; export index 1,865 B / `657815ec19cb493ebe76f56a3421e4bfaf3453ed5a94fbac2c0d648be5a7f04d`. Bound plan `7b39ca1ae8c3c8dbb0b8cc7f523db1ebfa49e846a50b5bc62c221891d0885e8f` напрямую связывает этот producer с Source20.

Проверены все 12 фактических argv/cwd, exit0, native direct_reaped/active_zero/handles_closed, отсутствие job termination/deadlines/issues, 24 acquired/complete/EOF/closed I/O, reader joins и CLOSED completion. Все 24 pre/post maps содержат 4933 входа и побайтно совпадают с approved plan, в том числе 4893 source entries. `original_input_writer_joined=false` соответствует `stdin_mode=null`, а не потерянному writer. Original host phase78 (RDC113676, controller103896, WSB105888) закрыта 11:46:04Z; control export79 (RDC110016, controller107992, WSB121776) закрыта 15:22:01Z. Оба host и guest exit0 подтверждены исходными `.exit.json` и JSON stdout.

Root отдельно разрешил завершить DATA collection без сборок/тестов. Через прежнюю sandbox-среду и прежний `original-owned-capture-pattern-v1.txt` выполнены fresh DATA phases80/81: существующий `bind_producer_receiver_data.py` и export двух receiver metadata. Оба закрыты exit0; receiver19,943 B / `4e0dace285f41d156d8c87f633fcdda0a386ee58d2f6503b9df0f087294508f4`, binding1,264 B / `6b2e6411afa034f33772aaea1d8af0a340141bdf5a915d6ab214ffdbf7cd253e`. Существующий independent comparer подтвердил оба exact byte render; receipt2,994 B / `27ae398e63b40e07ae3405f6fdbbb2b5a9279787393ebeb87772370fddb0f81b`.

**Финальное получение actual outputs завершено.** Phase82 `82-source20-producer19-data-receiving-audit-v1` запустила существующий DATA-only `receive_final_producer_data.ps1` с прежним approved plan; phase83 `83-source20-producer19-closed-export-data-audit-v1` выполнила существующий exporter `-Package ProducerClosed`. Последний допускает export только после PASS/CLOSED receiver и наличия всех28 исходных DATA files. Оба original host/guest exit0, исходные wait/readers/dispose завершены; никаких build/test/cache-copy/kill процессов этот приём не запускает.

Корень пакета относительно `local work root`: `source17-sandbox-profile-probe-20261130-v1/results-runtime11-v1/source20-producer19-native-closed-v1/`.

**Таблица 3 — Принятые DATA receipts Producer19.**

| Файл | Bytes | Live SHA-256 |
|---|---:|---|
| `final-product-helper-inputs-v19-root-receiving.json` | 22033 | `b8377deac6792f2218307a1327a27878be71f69195539ad8fa7e2cd3355a48b3` |
| `compiled-inputs.json` | 5610 | `5bf9180774a6bf4924596fcab38e9a45954e913c3233ff4ece836edec7413020` |
| `export-index.json` | 13783 | `25e4eacdbdac0dd3de6767fd024c9129b47d7337f60b59a3411a2b332f97f379` |

Receiver: `status=PASS`, `closure=CLOSED`, `physical_complete=true`, `input_issues=[]`, `output_receiving_errors=[]`, `actual_commands=planned_commands=12`, `input_files_verified=planned_input_files=4933`, `step_maps_verified=command_captures_verified=24`, `export_source_files_verified=4893`. Приняты 6 helpers, 7 staged sources и2 Product по3 файлам; компиляторные и Product metadata связаны с source/epoch. Независимая live сверка всех28 экспортированных файлов общей длиной32765 bytes и их ссылок на capture records дала0 mismatches; 29-й файл каталога — сам export index. 24 командных capture содержат5122 bytes, два parent capture пусты и имеют согласованные hashes. Root затем самостоятельно сверил оба основных receipt, PASS/CLOSED fields и все28 live hashes и закрыл приём Producer19.

Точные12 команд: `copy-closed-baseline-caches`, `stage-exact-source-and-helpers`, `build-validator`, `build-test2json`, `build-job`, `build-contained`, `build-namespace`, `build-cli`, `check-foreground-framed-parser`, `build-marked-product`, `build-native-product`, `receive-compiled-inputs-data`. У каждой exit0/CLOSED. Это исходные команды11:43–11:46Z; DATA-приём17:32–17:42Z их не повторял.

Бинарники сохранены в прежней guest-среде. Helpers и marked Product — `mcp-acceptance-rebuild-20261127-v1/final-product-helper-inputs-v19/` и его `marked-bundle/`; tagged native Product — `src20/.scratch/qualified-final-native-product/bundle/`. Это готовые compiled inputs для существующего Runtime13 driver после привязки его request к принятому receipt. `full_acceptance_executed=false`, `full_acceptance_pass=false`; source/runtime/negative тесты данным приёмом не исполнены.

**Исторический B2 остаётся отдельным.** `latest_continuations_reads.json`, content[1], timestamp `2026-12-01T16:30:52.769531+00:00`, B.source = `b44453d4dd74bf25e513eb1ec527a9aab6709d82`, parent=`db5a70f0…`. Original117236 имеет FAIL перед command11; первое 10-command receiving hash `5db6b085a5424d323b1bf2ec6cfca60e1aec1538752f02d8ab5361c433091d0c`. Diagnostic98384 не восстанавливает неизвестный original OS error. PS5.1 original118716 — `HEAD0/preflight0/markedProduct1`, 3 commands/6 captures/6 joins; ParserError до body. Receipt `83dbf46e2165b080f0e2137dba8e4e44ff8d12da48242920cc9d03679c7ae6e8`. Эти FAIL не относятся к успешному Source20 Producer19. B2 имеет отдельный6-file delta +601/−21 и собственные cleanup-policy/Windows tests; сохранять его без автоматического включения в1553 и без второго обязательного Product build. `build.ps1` обоих исходников имеет один Git blob `8d042c8e8417b579bf7ace90da1a73d8b5484b2e`; его `#Requires -Version 5.1` сохраняет отдельный вопрос объявленной совместимости, при штатном `pwsh ./build.ps1` [2, :366]. Уже полученный PS5.1 ParserError не требует повторного воспроизведения на тех же байтах и не отменяет два принятых Product B1.

Приём выше использовал существующие поля, отделив ошибку JSON-передачи от успешной сборки. Для следующего потребителя сохраняются следующие полученные связи:

1. Полные source commit/tree/parents и точный 9-file delta; реальные pre/post image hashes и неизменённость остальных существенных входов.
2. Команда исходного producer, рабочая область, точная toolchain/environment и привязка локальных зависимостей; terminal exit original process. Путь original control/receipt должен указывать на этот Producer19, а не на другой каталог с совпавшим номером.
3. Уже полученные original process/Job/I/O outcomes с завершением children, reader joins/EOF и closure handles/capture. Сохранять отдельно build result и collection/parsing error, не заменять первичный результат поздней ошибкой.
4. Существующие manifest и outputs: Product entry set, identity, helper/test binaries по их ролям; hashes/bytes и реальное наличие. Сверять готовые результаты, не создавать новые receipts задним числом и не повторять producer.
5. Принятие копии caches только после закрытия donor и при совпадении относящихся к ней inputs; уникальные, active и UNKNOWN материалы сохранять вне trash.

Сейчас не установлены конкретные names/argv ожидаемого отрицательного wrong-SHA запуска для Source19, поэтому они здесь не выдуманы. Публичный план `:61` отличает новый сценарий wrong-SHA от невосстановленного исторического argv. Правильный oracle нового запуска: тот же принятый API image/namespace и неизменённые остальные inputs; одна намеренно неверная checksum; наблюдаемый отказ именно owner admission, отсутствие запрещённого child/effect и полное закрытие ресурсов. Его выполняют после положительного full. Исторический argv сохраняется как UNIDENTIFIED; новый отрицательный сценарий имеет собственную идентичность и не выдаётся за восстановленный старый.

## 5. Что переиспользовать и что не дублировать

**Таблица 4 — Разделение проверок по ответственности.**

| Уже имеющийся результат | Повтор без новых входов | Что остаётся отличной проверкой |
|---|---|---|
| История 717 roots: 712 PASS + 5 SKIP на четырёх runs/трёх Source | Не повторять ни Go-тесты ради восстановления, ни уже принятый DATA parser | Два обязательных whole commands на изменённом конечном Source; старый aggregate не покрывает его |
| Source20 Producer19 actual12/12 exit0/CLOSED, compiled DATA accepted, export28/28 hashes MATCH | Не пересобирать и не повторять выполненный DATA приём | Bind существующий Runtime13 driver/request к принятому receipt; затем остающиеся функциональные критерии |
| Адресные Serena/CLI PASS на `1553fef5` | Не повторять ту же выборку без изменённых relevant inputs | Реальный Product/Serena и full package inventory согласно остающимся критериям |
| Source17 27 roots/22 children | Не объявлять повторной общей квалификацией | Неисполненные real preparation/qualified Product paths |
| Public runtime7 verifier | Не добавлять параллельный framework при достаточном текущем owner | Проверить current bound inputs и вывести конкретные 44 outcomes из его ledger |
| #671 oneAPI/self-heal/CMake preparations | Не заводить заново defect/patch/PR и не повторять старые red whole suites | Receive once у существующих владельцев; #666 с собственной source binding |
| CST native test в accepted default full | Отдельный identical run не нужен | Его actual compiler/result/closure, если их ещё нет |
| Host CST `db5a70f0…`, 01 Dec 09:02Z, один root PASS | Не повторять тот же native root; исходный guest runtime12 FAIL сохраняется | Привязка существенных inputs при использовании результата для другого candidate |
| API и CLI stderr checks | Не сводить в один дубликат | API проверяет rotation/threshold; CLI — реальный panic/error routing |
| Стандартный и tagged режимы | Не удалять один как «повтор» | Разный state resolver contract; обязательны оба [1] |

История 717 первично опубликована в `historical-cli717-recovery-20261128/README.md:23–45`: четыре исходных runs, точные Source `31d973e1…`, `53feceee…`, `25f9a798…`; два исходных FAIL сохранены. Поздний DATA parser receipt в §8 подтверждает историю, не превращая четыре runs в один full PASS. Публичные private raw captures отсутствуют, поэтому данный аудит не утверждает, что самостоятельно пересчитал их hashes.

## 6. Минимальный остаток

1. Source20 `1553fef5…` / Producer19: identity, original control closure, actual Product/helper outputs и export28 уже приняты, включая независимую проверку Root. Следующая зависимость — привязка существующего Runtime13 request/driver к receipt `b8377dea…`; новый producer не требуется. Принятый host CST `db5a70f0…` сохраняется без повтора. B2 `b444` не создаёт второго обязательного Product-build маршрута.
2. Если подтверждённые адресные критерии на этом исходнике уже выполнены, не запускать их повторно. Проверить, что current full driver связан с accepted Product/helper/native Serena inputs и целиком сохраняет §2; не переносить Source17/#671 scoped PASS.
3. Один приём обеих полных исходных команд с полным event inventory, таблицей 44, дополнительными существующими mandatory roots, реальным native CST и original closure. При уже существующем таком результате — принять его, не запускать новый.
4. Отдельный согласованный wrong-checksum control на том же принятом образе; приём точной причины отказа и закрытия.
5. Собственное и уже требуемое независимое ревью актуального delta; обновить один текущий план #664, опубликовать code scope в существующий #666 через разрешённый обычный gate. Никаких новых PR, merge, ручного CI или дополнительного quota reviewer от этого аудита.

Producer19 control и actual compiled outputs PASS/CLOSED уже подтверждены. До завершения последующих runtime criteria нет основания объявлять полный PASS. Исторические HELD/UNKNOWN остаются в собственных scopes; они не обнуляют принятый свежий исходный результат.

## 7. Источники и обозначения

1. [`AGENTS.md`, #664 `072e1259`](https://github.com/applicate2628/mcp-local-hub/blob/072e1259c7a9ab580ec549f968040c8454dcc0be/AGENTS.md), особенно строки 18–31, 33–45 и 55–61. То же source code scope применимо к #666 общего предка; более глубоких AGENTS в дереве #666 нет.
2. [`docs/agent-runbook.md`, #666 `15bd59a7`](https://github.com/applicate2628/mcp-local-hub/blob/15bd59a7cd2f0a5a4495215eb8f5dcf3c20a54d4/docs/agent-runbook.md), строки 15–28, 347–390, 1277–1346. Исторические инструкции merge в runbook перекрыты текущим AGENTS.
3. [`docs/qualification/source17-targeted-qualification-20261130.md`](https://github.com/applicate2628/mcp-local-hub/blob/15bd59a7cd2f0a5a4495215eb8f5dcf3c20a54d4/docs/qualification/source17-targeted-qualification-20261130.md), строки 12–54.
4. Исторический runtime7 на #664: [`source-bindings.json`](https://github.com/applicate2628/mcp-local-hub/blob/072e1259c7a9ab580ec549f968040c8454dcc0be/docs/modernization/verification/acceptance-final-completion-20261129/source-bindings.json) связывает role `runtime7/prepared/driver_successor.py` с payload `566d0cff60548783a19efa922b65b6a481d541d15ff40107d3c63af36a1bf8d5.txt.template`, Git blob `1d0b0e441d65e10c683e264d64c1f8a66b4024ae`; role `runtime7/bound/receive_full_final_closed.py` — payload `81c58d0dbd73ef5d16bbc2887a0bb87c82eaa7a9ef817c155ce78692f96012db.txt.template`, Git blob `46de84e632ae47c3eaf6d9abbb9dea2998ffb920`. Локальные staged копии названы role-путями; их строки цитируются в §2.
5. Все упомянутые `internal/...` и `servers/...` в §3 прочитаны на точном #666 `15bd59a7cd2f0a5a4495215eb8f5dcf3c20a54d4`. Сохранены в соседнем `pipeline_audit_sources/` для Root; это копии для чтения, не выполненная рабочая копия.
6. [Canonical Orchestrarium governance](https://github.com/applicate2628/Orchestrarium/blob/main/shared/AGENTS.shared.md), прочитана через GitHub connector: functional-first, reuse, current hold scope, evidence/ownership и distinction execution/capture/persistence/finalization/interpretation.
7. Root-provided `wave_plan_partial.txt`, `wave_status_partial.txt`, `latest_continuations_reads.json`, затем отдельно разрешённое прямое чтение Wave. Проверены Source20 Git object, original phase78/79 и три original control files; последующие DATA80–83 выполнены исключительно по поручению Root в прежней среде. Прочитаны полностью текущие binder132lines, receiver221lines, exporter87lines, host capture pattern39lines и comparer65lines. Primary DATA receipts таблицы3 и исходные phase start/exit/streams сохранены в своих относительных каталогах; публичные пути используют обозначение `local-work-root` без абсолютных private prefixes.

### Термины и сокращения

CLI — интерфейс командной строки; API — программный интерфейс; PR — запрос на включение изменений; SHA/Git blob/tree — идентичности содержимого/дерева; SHA-256 — контрольная сумма. PASS/FAIL/SKIP — успех/ошибка/пропуск; CLOSED — завершение исходных ресурсов, отдельно от успеха. Product — квалифицированный комплект launcher/исполняемого продукта/identity. MSVC — компилятор Microsoft Visual C++; SDK — набор системных заголовков и библиотек. CST — CST Studio Suite; здесь квалифицируется native test-frontend. WSL — Windows Subsystem for Linux. EOF — конец потока. MCP — Model Context Protocol. `GOFLAGS` — дополнительные флаги инструмента Go. Receiver — существующий принимающий проверяющий механизм; его имя само по себе не доказательство исполнения.
