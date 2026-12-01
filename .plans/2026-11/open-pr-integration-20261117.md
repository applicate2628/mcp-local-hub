# Единый план работ MCPHub

<!-- current-consolidation-20261201:start -->
## Актуальная сводка выполнения и интеграции — 1 декабря 2026, UTC

Этот раздел заменяет текущую оперативную сводку **в существующем** `.plans/2026-11/open-pr-integration-20261117.md` владельца #664. Исторические результаты, исходные FAIL/UNKNOWN и связанные квитанции сохраняются. Это текущая сводка статусов и зависимостей; работа и публикация продолжаются в уже определённых существующих владельцах.

**Срез сведений: 1 декабря 2026, 20:51 МСК (17:51 UTC).** Готовность всего A–D не принята. Портфель проверен полностью на уровне 43 PR, точных head/base, всех изменённых путей и формальных reviews; построчно проверены выбранные владельцы, перечисленные в сопроводительных отчётах. Полный построчный аудит всех 43 PR и всех частных подготовленных изменений не заявляется. Никакой merge/close и никакой новый Product/test запуск этим аудитом не выполнялся.

**Дополнение после публикации, 1 декабря, 21:26 МСК (18:26 UTC).** Повторная проверка портфеля: те же 43 открытых Draft PR, все base неизменны; сдвинулись только документальные головы #664 → `2d204ae7069ef515c8ef427b1f5c892d96e4ffd2` и #623 → `d9dd4fadabe4b968a540e630d3e9f48c10326a8b`. В #623 опубликованы ровно две исправленные ссылки; весь файл прочитан обратно и совпал с просмотренным кандидатом. Рабочие plan/status и README папки 14 заявок направлены на обновляемую ветку #664. История status побайтово совпала; история plan сохранилась полностью с отдельной вставкой текущего владельца #660 на 4049 байт. Вставка сохранена, её новый остаток учтён в таблице 5. Реестр 43 head/base в таблице 7 остаётся исходным датированным снимком.

**Позднее поступление, 1 декабря, 21:51 МСК (18:51 UTC).** После документального `62cd7f2e` другой действующий владелец опубликовал [#660 `0595bd9a`](https://github.com/applicate2628/mcp-local-hub/commit/0595bd9ad816b161f3f5745da0cfde12c085449a): один commit после `f542c85f`, восемь файлов, удерживаемый installed incumbent, передача build binding из setup, календарный duration и logon scheduling comparisons. Код больше не считается только private prepared R2; его не писать повторно. Новая дельта учитывается отдельно от датированной матрицы пересечений. Факт публикации не закрывает ordinary native install/upgrade/readback/rollback и не переносит на новый head исторические PASS. Получить имеющиеся exact-source receipts у текущего владельца прежде, чем выбирать дополнительные проверки.

### Содержание актуального раздела

1. [Правила принятия и границы](#1-правила-принятия-и-границы)
2. [Принятые результаты A и C; три независимые когорты B](#2-принятые-результаты-a-и-c-три-независимые-когорты-b)
3. [Все 14 заявок и единственные действующие владельцы](#3-все-14-заявок-и-единственные-действующие-владельцы)
4. [Порядок завершения по зависимостям](#4-порядок-завершения-по-зависимостям)
5. [Подготовленное, опубликованное и исключённые повторы](#5-подготовленное-опубликованное-и-исключённые-повторы)
6. [Полный действующий остаток и критерий завершения](#6-полный-действующий-остаток-и-критерий-завершения)
7. [Реестр всех 43 PR с точными ссылками](#7-реестр-всех-43-pr-с-точными-ссылками)
8. [Источники и границы аудита](#8-источники-и-границы-аудита)

### 1. Правила принятия и границы

Здесь head — текущий commit ветки PR; base — commit ветки, в которую он направлен. Source означает точный комплект исходников, Product — полученный исполняемый продукт. Root в квитанциях — принимающая сторона; test root — верхнеуровневый тест, subtest — его подслучай. FFI — граница вызовов Go/Rust/native; API — программный интерфейс; Windows Job — объект владения группой процессов. Custody означает сохранение исходного владельца ресурса до доказанного закрытия, а не повторное обнаружение процесса по имени.

Единица приёмки — конкретный source commit и выбранные байты входов, исходная операция, её наблюдаемый результат и закрытие принадлежащих ей ресурсов. `exit 0`, известное имя теста, совпадение версии пакета или число процессов сами по себе не доказывают функциональную готовность и закрытие. `NOT_RUN` означает отсутствие запуска; `UNKNOWN` — недостаточную определённость наблюдения; `FAIL/CLOSED` сохраняет отказ и отдельно подтверждённое завершение. Принятое ограниченное свойство не повышается до полного Product PASS.

Владелец исправляет первопричину один раз в существующем небольшом PR; потребитель принимает эту реализацию. Сводный #671 не становится местом повторной реализации всех зависимостей. #664 хранит координацию и доказательства, а не новую параллельную реализацию. Для подготовленных, но ещё не опубликованных правок статус `prepared` сохраняется: отсутствие правки на GitHub не означает отсутствие уже выполненной работы.

Текущий public master: [b74b15b7d85516cc75779b09484c0f7f24908f15](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15). Wave master наблюдался отдельно на `0fc2e50634b55ade30152e50cdbb17caca698e8f`; это не один и тот же исходник. Все 43 PR — Draft; 33 формальных review имеют состояние COMMENTED, APPROVED нет, ни одно не привязано к текущему head. У #635 два исторических thread разрешены; во всём полученном реестре неразрешённых thread нет. Это не «ревью пройдено» и не утверждение об отсутствии иных частных review-артефактов.

### 2. Принятые результаты A и C; три независимые когорты B

**Таблица 1. Принятые результаты и точные пределы.**

| Набор / владелец | Что принято и переиспользуется | Что остаётся за пределами принятия |
|---|---|---|
| A01, installed `bae423b791b3f826ca06c2c1ddf034ed6be4f32e`; #671 | Запуск 111480: actual foreground `setup --clean` 121224 — exit 0, original Wait и Close того же handle, новая installed receipt/event, три recovery leaves отсутствуют при двух наблюдениях, Supervisor ready. Root receipt 4011 B, SHA-256 `f94e5b254a5b3eff47ab6e17ded7347b3940e927736f9d880d96dd277b0a64f4` | Parent native-handle-close в v31 не наблюдён; не приписывать его foreground close. Этот результат не закрывает все старые SView Task/custody инциденты |
| A, stopped-policy liveness; #660 → #671 | Шесть исходных subject commands 120344 завершились 0; accepted scoped suppression и реальные policy/XML/events. Исходный final reporter exit 1 сохраняется | Нет нового Product повтора; две полные 10 MB rotated carriers не получены и не используются как доказательство; unique invocation-event ID и logger-close не заявляются |
| A strict8; #660 → #671 | Исходные 112140: 57 commands, 114 captures, 271 сохранённый DATA path; actual Task create/delete, conflict/rollback; исходные public exit `0,0,0,0,1,0,0,1` соответствуют сценариям. Controller exit 0, reaped, 114 reader joins. Root receipt 17603 B, SHA-256 `1d41efd359284d1101880b6cf243c15ad89254bfdc1cbe341275f6e567b1d076` | Не выполнялись Task.Run/logon и положительное installed interactive recovery. Последнее принятое состояние generation 156: strict=false, autorun=false, GUI stopped. Срок самого раннего временного Stop истёк 16:52:01Z: актуальное состояние следует заново прочитать, нельзя считать его по-прежнему остановленным |
| A plain setup; #671 | Отдельно приняты compile 109908 и read-only plan 97052: 47 factories, 0 planned operations; существующие source/receipt связаны | Actual plain `setup` NOT_RUN. Receipt mode=upgrade не доказывает no-op setup-mode transaction. Нужны актуальные policy/Task/PATH/EventLog/recovery/selected disabled entry/Supervisor owner и ограниченный actual-effect scope с актуальными входами |
| C RUST-02 + RUST-01; #631 | Combined source [775707b27925bb5c9909624c66de735498728ff1](https://github.com/applicate2628/mcp-local-hub/commit/775707b27925bb5c9909624c66de735498728ff1): 4 builds, 23 Rust unit PASS; отдельный полный ordinary Go `-race` successor 57 roots / 86 subtests, 0 FAIL/SKIP. Полный сохранённый JSONL 128892 B, SHA-256 `470c34021581c05a9598903482ffb7be8bfd7b3283d89e2a40ef576d787bec42`, независимо разобран. Current #631 cfd4340 — evidence/docs после квалификации | RUST-02 intermediate [0f14e2d56064d90de1ac46ae60108935f72aa42f](https://github.com/applicate2628/mcp-local-hub/commit/0f14e2d56064d90de1ac46ae60108935f72aa42f) отдельно не квалифицировался. Первый полный ordinary FAIL из-за fixture input и targeted repair остаются отдельными. Synthetic raw-zero presence не доказывает естественное появление zero code после OS failure |
| C identity/custody; #631 | V2 identity 28 B с отдельным token_close_failed; legacy V1 24 B и callback V1 120 B сохранены. RUST-02 сохраняет V1 outcome 48 B и наличие ошибки независимо от числового кода. Headcfd45 принят: 44 source files тождественны, 45-й README отличается только portable-path текстом; receipt v2 2327 B, SHA-256 `492854cfaa2762276f0b0bf7e35b3b4e7b908eead0a18ed5bf3c3771906b6e12` | Legacy V1 не становится lossless zero-presence fallback. Это 45 выбранных source pins, не тождество всей рабочей копии и не Product adoption Rust |
| Go Windows reader; #627 | В каждом ordinary/tagged режиме 14 roots / 38 subtests; 23 реальные protected-original CloseHandle failures и отдельные recovery actions; три настоящие ReadFile lock failures. Accepted custody/admission сохраняются | Race в этой qualification не выполнялся; Source16 full FAIL остаётся. Rust reader с injected close outcomes не наследует Go native-close PASS |
| POSIX reader; #668 | Приняты прежние 5 roots / 15 subtests per mode и Source52 consumer 3 roots / 7 subtests per mode | Не проверен обнаруженный FIFO-blocking путь; не закрыты Windows→WSL interrupted HOLD/timeout ownership и весь Product |

Для A installed source product SHA-256 `147b42930a51c751b0b1884a9ebfd7958cec13699fde87e906e456ed70df62a0`, launcher `e063d49285d10acd3fedb12638eb34d6d4ccc114a4c3f6b4e4932262f3fecfd6`, transaction `c14951e943630a0bff08d440384d6917`. При изменении одного из этих входов нельзя молча переносить installed acceptance.

**Таблица 2. Три когорты B — разные исходники, исходные операции и объём доказательства.**

| Когорта | Точный source / исходные данные | Текущий статус и единственный следующий шаг |
|---|---|---|
| B1: Source20 / Producer19 compiled DATA | Private commit `1553fef5f448eb6ed3df92395f9f040339e985ca`, tree `35f32284d143c508bcf2eb132bb9705286f68c46`, parent `a2f92d6912db252905e63d5ea66eebf31d119085`; найден исходный private Git object. Это 3 commits / 9 files после db5a70f0 | **Identity RESOLVED; Producer19 DATA ACCEPTED, независимо проверено Root.** Все 12 команд exit0/CLOSED; 24 I/O и 24 maps × 4933 pins, включая 4893 source files, совпали. Существующий receiver phase82 принял actual 6 helpers и 2 Product по 3 files; phase83 передала 28 DATA files / 32765 B, все live hashes MATCH. Root receipt 22033 B SHA-256 `b8377deac6792f2218307a1327a27878be71f69195539ad8fa7e2cd3355a48b3`; compiled 5610 B SHA-256 `5bf9180774a6bf4924596fcab38e9a45954e913c3233ff4ece836edec7413020`; input/output issues пусты. `full_acceptance_executed=false`, `full_acceptance_pass=false`. Бинарники сохранены в прежнем guest. Runtime13 Request85 → inputs86 → Bound-export87 завершены, все исходные владельцы CLOSED; четыре DATA-файла / 557067 B независимо сверены Root. Request SHA-256 `87c1a886658348967079a68977f0ddfa8c4d63b77c5172791edb735663eac5aa`, binding `04dc6a1a9cb8113f1efc3940ad40196c58644f2b6650bd51b91c6e217223282d`, runtime-inputs `6be9831544a13ea2b276eb80686588c84efd70d2ed99c4cf66b521fe0c63c2a6`. Статус `BOUND_NOT_EXECUTED`, candidate templates ещё `reviewed=false`; metadata binding не является чтением/приёмом payload или исполнением runtime. Следующая зависимость — review точных templates/driver, штатные prepare/delivery и ещё непокрытая полная приёмка. Producer, сборки и завершённые DATA-приёмы не повторять |
| B2: continuation b444, v34 | `b44453d4dd74bf25e513eb1ec527a9aab6709d82` — отдельная сестринская ветка db5a, не тот же Source20; Producer117236 FAIL: первые 10 commands CLOSED, cmd11 CreateProcessW отказал до child, original OS error не записан, следующие 3 NOT_RUN | First10, отдельный control-v2 CTRL_C и независимый diagnostic 98384 приняты в своих пределах. Diagnostic error `0xC0070005` не восстанавливает потерянный original error. PS5.1 original118716 FAIL/CLOSED: 30 cases / 26 long paths PASS, canonical build.ps1 ParserError до body; native Product/DATA tail NOT_RUN. Сохранить как исторический FAIL. B1 source/producer и его DATA уже приняты. Сохранить уникальный B2 delta шести файлов для сопоставления. Оба source используют один build.ps1 blob `8d042c8e8417b579bf7ace90da1a73d8b5484b2e` с объявленным `#Requires -Version 5.1`; известный ParseError требует адресного решения совместимости. Не повторять его диагностику на прежних байтах, два Product build или полный B1 ради B2 |
| B3: CST native C frontend | `db5a70f0e370c5704942451cfe7b84d9fc1c352e`, tree `b0f6ba700c7d2f17a9d9c611ca0eee307e6878af`; 4893 source files до/после, 2972 toolchain files 276729146 B; MSVC 14.52.37025 / SDK 10.0.26100.0 | `TestCstDirectFrontendCrossesGoCapabilityAndFixedLocalPipe` 1 root PASS, 0 FAIL/SKIP, 1.83 s; 6 commands CLOSED, 12 captures/joins. Original receipt 60035 B, SHA-256 `0a2236fb0d8206bc55da85e57f148e483309ea66cd79b86d0baba314d34db3cd`. Принять по exact input binding; не повторять идентичный запуск ради новой записи. Это native C image/local pipe, не коммерческий CST solver, не installed route и не полный B |

B1 не отменяет B2 FAIL и не является тем же запуском, что B3. Старые guest Source19/runtime12 FAIL и HELD сохраняются. Source17 targeted 27 roots / 22 subtests не заменяет full mandatory gates; исторические 717 = 712 PASS + 5 SKIP относятся к нескольким запускам/Source, не к единому полному PASS.

### 3. Все 14 заявок и единственные действующие владельцы

Назначение ниже фиксирует **ответственного за завершение**, а не объявляет причину каждого симптома установленной. «Потребитель #671» означает приём уже исправленной зависимости. HFSS source-query сохраняет собственный действующий work-item; metric-export #681 не поглощает его предметную область. Полные исходные tickets сохраняются в bug inbox; здесь оставлен только актуальный остаток.

**Таблица 3. Все 14 tickets → существующий владелец → точный остаток.**

| № / ticket | Единственный основной владелец и потребитель | Принято / точный оставшийся результат |
|---|---|---|
| 1. `2026-09-27-hfss-mcp-readonly-source-query-gap.md` | Существующий `work-items/active/2026-09-10-post-0436-remaining-plan/`, HFSS source-query owner; #664 координирует доставку, #671 принимает | F1/F2 и synthetic 781 PASS / 1 SKIP не закрывают actual public tool: private getter дал данные, public отказал `settlement_failed`. Получить original Job/custody settlement; затем один read-only no-solve путь для 4 saved designs с тем же project/mesh hash, material assignments/default/evaluated, body roles, effective boundary law/side/precedence/reference conductors и source IDs. Не угадывать физику по именам/count; отсутствующее явно unavailable. #681 — отдельная проверка записи mesh artifacts |
| 2. `2026-09-29-mcphub-sview-serena-dynamic-pool-migration-blocked.md` | Реальная Serena migration/preparation #637; принимающий caller #666 | `reconcile exit 0` был deferred no-op; workspace на 9150 не orphan. Сохранить намеренный Codex symlink, global OFF/project enabled-only. Завершить именно earlier-effect rollback/borrow custody, scoped migration и фактические SView listener/workspace identity/hidden Windows readiness, без потери других клиентов |
| 3. `2026-10-04-mcphub-aggressive-cleanup-includes-active-codex-host.md` | Creator-bound cleanup owner #671; #682 только unattended containment | Refusal до census/token/effect и сохранение 18 protected identities уже подтверждены. Остаток — положительный retired-resource сценарий с актуальными held identities и доказанным отсутствием active/shared leases. Preview-only таймер не доказывает безопасный positive cleanup; no apply к старому preview |
| 4. `2026-10-04-mcphub-graft-adopt-readiness-and-job-reap-failure.md` | Existing adoption/readiness/Job lifecycle в #671 | Symlink/global rollback и отсутствие manifest/task/port подтверждены; первопричина host readiness не установлена, original Job settlement не получен. Разобрать actual launcher/protocol failure и динамических descendants через исходный Job; lifetime count 6 и captures 4 не равны 6 live и не дают права на name-based kill |
| 5. `2026-10-05-mcphub037-canonical-task-retention-failure.md` | Canonical Task retention #660 → #671 | Private исправление и отдельный Wave 0.4.64 canonicalize accepted; два исторических stores сохраняются. Остаток — тот же SView legacy Task: удержание XML/store reference, transactional command rewrite, full native Task readback и original-store settlement; затем hidden startup/endpoints. A01/strict8 иной cohort не закрывает его автоматически |
| 6. `2026-10-10-mcphub-gdb-metadata-call-latency-budget.md` | GDB timing/lifecycle #673 → #671 | Существующий bounded implementation проверить по actual installed phase trace: startup/setup/metadata/end-to-end в согласованных 100 s work / 120 s whole. Причина observed 35.7/40.3/64 s пока не установлена; native bridge fixture и увеличение timeout не заменяют installed acceptance |
| 7. `2026-10-14-mcphub-codex-layered-adoption.md` | Existing configured-source/adoption owner, принимающий #671; #680 потребляет тот же Project Service | H6 isolated configured readback accepted: global OFF/project flag-only ON, stale-byte refusal, оба TOML сохранены. Остаток — actual Codex native merge, selected-client-only route, исходные symlink/comments и rollback, actual protocol/project identity. Не создавать второй parser/adoption route; PATH `mcphub` должен проверяться как настоящий prerequisite |
| 8. `2026-10-15-mcphub-0437-stale-shipped-mcp-pins.md` | Bundled catalog/generator #671; Serena pin owner #672 | Latest выбранные pins и уже собранные receipts переиспользуются. Доставить согласованный catalog с фактической installed provenance, MCP initialize/list/read tool и rollback/state preservation. Graphify 0.9.124 wheels, PaperSearch 0.1.4 и LLDB 23.1.6 пока prepared; broad «обновить всё до latest» и переход SDK без потребности исключены |
| 9. `2026-10-18-mcphub-0441-npm-native-startup-stale-path.md` | Installer/runtime convergence #671; зависимость Task #660 | Generated convergence доказал 2 owned rows; 13 старых rows с неясной provenance сохраняются. Остаток — обычная native npm установка → durable canonical Task action → actual Supervisor pipe identity/ready → выбранный ST initialize/list/read call/delete. Старый NVM-path и отдельный pipe-generation error не объявлять одной доказанной причиной; saved Stops/privilege/client state сохранить |
| 10. `2026-10-21-mcphub041-codex163-project-profile-compatibility.md` | Тот же configured-source owner, принимающий #671; #680 Project Service consumer | Квалифицировать текущий Codex package/profile и обычные project-scoped MCP через native effective config. Actual branch старого generic refusal ещё не traced; нужна полезная non-sensitive prerequisite diagnostic. Не ослаблять profile/PE checks и не считать profile acceptance равным tool receiving |
| 11. `2026-10-28-debugmcp-endpoint-unreachable.md` | Provider integration/lifecycle #671 | Standalone Microsoft DebugMCP 0.1.3 уже дал initialize/17 tools/2 read calls. Остаток — affected Desktop chat actual read call и Hub-owned lifecycle/stop/restart без разрыва существующих shared consumers. TCP success/HTTP 400 не доказывают причину 300 s timeout. Старый VS Code health-check — отдельный upstream факт; новая копия сервера для обхода не требуется |
| 12. `2026-11-14-mcphub-debugger-routes-unavailable.md` | Installed debugger receiving #671; реализацию поставляют #673 и #677 | Private GDB 18.1 calls не заменяют endpoints 9129/9130; общий fixture FAIL по lifetime count сохраняется отдельно от exit/EOF. Остаток — installed namespace/ports и actual read-only GDB + LLDB tool calls, original identities и closure. Успех DebugMCP не является успехом этих двух маршрутов |
| 13. `2026-11-18-mcphub-sequential-thinking-cross-client-state.md` | Existing route/project enrollment и isolated-stdio owner #671 | ST 2.2.0 private A/B isolation и B-survives-A accepted. Latest local plan уже содержит prepared production route/session-local wiring и real-provider proofs; старое «только test caller» не является актуальным отсутствием реализации. Принять точный подготовленный source в существующем owner и получить остающуюся installed acceptance двух настоящих зарегистрированных клиентов: branch/history scope, continuity, distinct held identities, B survives A, cleanup/rollback. Повторная реализация wiring, новый pool/Rust rewrite не нужны |
| 14. `2026-11-27-mcphub-wave-windows-large-daemon-tree.md` | Existing lifecycle investigation #664; observation #628, receiving #671 | 204 tree / 66 mcphub не равны 155 managers; manual stop и уменьшение freezes не устанавливают причинность. Собрать before/during/terminal actual PID+creation/leases/Job/handles/memory/connections на последовательных и параллельных subagent cycles, crash/sleep/restart. Проверить actual effective config/register inheritance и Apps/Browser/ComputerUse connection/cancel/isolation. Постоянные shared servers сохранять по контракту; lane-owned дети завершать в своём lifecycle |

`mcphub_codex_final_reviewed_prompt_ru.md` уточняет ticket 14 и не создаёт пятнадцатую задачу. Сравнение «не запускать ненужное / native HTTP / существующий relay» выполняется по конкретному компоненту. Shared Apps pool не предполагается работающим по одному наличию feature; JS state, IPC trust, permissions и session boundaries сохраняются. Проверяются actual CLI/Desktop/subagent routes и dropped IPC/cancel/restart; отключение registration в конфиге само по себе не доказывает отсутствие процесса. Уточнять нужно источники удержания ресурсов, а не собирать ещё один глобальный REPL.

### 4. Порядок завершения по зависимостям

**Таблица 4. Последовательность интеграции и критерии перехода.**

| Этап | Существующий owner / зависимости | Результат, после которого переходить дальше |
|---|---|---|
| 1. Зафиксировать текущие входы | #664; latest continuation v34/v31; реестр таблицы 7 | Exact source/installed state/receipts связаны, старые FAIL/UNKNOWN сохранены. B1 source, original control и actual compiled DATA уже приняты; привязать существующий Runtime13 request/driver к принятому receipt до полного запуска |
| 2. Закончить подготовленные ограниченные правки | #660 liveness, #682 unattended preview, #671 forward-only relay/installer, #681 mesh validation, #680 pinned launcher | Actual current patch/base/dependencies сопоставлены; ordinary native gate выполняется только где остаётся конкретный непроверенный риск. Не публиковать другую private variant поверх accepted owner |
| 3. Serena provider и real preparation | Цепочка #632 → #635 → #643 → #649 → #637; точечные владельцы #646/#647/#650/#653/#654/#655/#661 | Реальные bootstrap SYSTEMROOT/WINDIR/COMSPEC/PATH, admission всех PATH directories и original preparation/cleanup. Caller stubs не заменяют owner. После этого принимают #666 и #671 |
| 4. Package isolation и Product gates B | #628 → #664 → #665/#666/#667; consuming Source selected explicitly | Source20 originals приняты либо остаток явно установлен; B2 PS5 loader не блокирует B1 и не требует повторного build. Только выбранная единая source composition с ещё не покрытым обязательным риском проходит обязательные build/vet/full/tagged gates и именованные roots; каждый FAIL у своего source |
| 5. Reader и native C | #668 с #627; process chain #625 → #644 → #631 | Согласованы пересекающиеся reader paths без потери Windows custody; устранён POSIX FIFO риск. Для #631 exact existing runtime/vendor profile → один prepared combined native-failure root/two cases; accepted RUST01/02 не повторяются без изменения риска |
| 6. Installed acceptance A и tickets | #660/#659/#669/#672/#673/#674/#677 → #671 → #680; отдельные #675/#676 | Fresh installed state после expiry Stop; plain setup, Task.Run/logon/recovery где предусмотрено; реальные affected clients/providers и ticket-specific остатки таблицы 3. Ни package PASS, ни закрытые fixtures не заменяют этот этап |
| 7. Завершение D и публикация | Существующие владельцы; координация #664 | Независимое собственное review changed scope, совместимость/security/complexity, обязательные receiving gates, результаты в действующих PR. Cleanup только подтверждённых собственных disposable файлов в trash; unique source/receipts/recovery сохраняются. После функциональных критериев — предусмотренные плановые проверки. Семь старых `.gz.b64` и семь завершённых транспортных/одноразовых файлов этой сессии, вместе 1258860 B, перемещены в R trash; размеры, хеши и отсутствие исходных копий проверены. Завершённая чистая worktree ремонта #623 перемещена штатным `git worktree move` в D trash; опубликованные head/blob прочитаны обратно. Disposition manifests и оригинальные квитанции сохранены, trash не опустошался |

Этапы 2–6 — ветви по указанным зависимостям, а не общий последовательный gate. C/old-v6/GT2 и POSIX FIFO не блокируют независимо admitted Windows A/B, если принимаемый source не содержит затронутого delta. Параллельны независимые зоны с отдельной ответственностью. Chain parents интегрируются до детей; base/head tuple сам по себе не означает необходимость rebase. У #665/#666/#667 относительно current #664 найден docs/work-items-only drift (2154 paths, 0 source), поэтому один этот drift не требует нового source-прогона.

Обязательные repository команды сохраняются буквально:

```text
go build ./... && go vet ./... && go test -count=1 -timeout 5m ./...
go test -tags=test_state_path_env -count=1 -timeout 5m ./internal/api/ ./internal/cli/
```

`5m` — timeout Go package, не повод ослабить gate увеличением outer deadline. 44 явно перечисленных наблюдения (22 per mode: 14 Serena migration, 2 canonical recovery, 3 API stderr, 3 CLI stderr) — проверяемый поднабор, не весь inventory. Также сохраняются обязательные existing process/transport, secrets recovery, peer strict-control, tagged public attach и Windows preflight/upgrade roots из pipeline audit. SKIP `TestSupervisorStderrSink_RecordsErrorExit` без redirected stderr остаётся SKIP. Wrong-checksum negative control выполняется после positive full на том же API image/namespace с единственным изменённым полем и original closure; потерянный старый argv не реконструируется догадкой.

### 5. Подготовленное, опубликованное и исключённые повторы

**Таблица 5. Известные prepared work и границы следующего действия.**

| Owner | Уже имеющаяся работа | Оставшаяся граница |
|---|---|---|
| #660 | Одно изменение liveness на LocalInstallMcphubPath для отсутствующей Task; selected WSL ordinary/tagged и Windows cross-compile. Новый локальный отчёт текущего владельца 18:00/18:15 UTC сохраняет отдельный retain-only R2 patch SHA-256 `c1013fe7ffad704784b30afc0147fd400227b627d2c442c2d7c6d03fcbbb0f89`: exact installed Product sibling + canonical WorkingDirectory допускаются только через удерживаемый V4 DispatchSet, повторное чтение Task и перепроверку файлов. В отчёте указаны 58 selected PASS в default и nogui, Windows cross-compile и шесть прежних POSIX fixture failures; исходные новые test receipts этим консолидатором ещё не приняты | R2 и сопутствующие проверки опубликованы текущим владельцем в exact head `0595bd9ad816b161f3f5745da0cfde12c085449a` (8 файлов после `f542c85f`). Принять имеющиеся результаты этого head; затем закрыть только непокрытые ordinary fresh install, upgrade/retention занятой задачи, readback и rollback в прежней тестовой области. Сохранить working Wave tasks. Не запускать второго исполнителя этой операции, не объявлять полную POSIX матрицу PASS и не заменять установленный incumbent по одному basename. Исходный отсутствующий-task сценарий и новый occupied-task сценарий различаются |
| #682 | Public preview-only 8cfbd695; private af4c689c, 4 overlay leaves сверены; unrelated worktree test сохранён | Wave и cReCS были elevated; нужен согласованный ordinary native gate и существующий Wave publication route. Containment не равно resource-lifecycle fix |
| #671 setup relay | Six-file forward-only patch `1253afda6b523756d604c0373de64e0885850d7dd4b9f23baf3401c2dbcfd1fe` на #671 `d4b20539`; actual read-only writer A/B | Принять самостоятельный forward setup у владельца установки. Old-entry repair остаётся отдельным: старый strict journal decoder отвергает новое command field; не связывать готовый forward patch с неготовой сменой journal schema |
| #671 installer/fixtures | Journal grouped fault fixture 17 prefixes; prepared API host-path separator fix и deterministic recovery dial-failure fixture | Fixture не доказывает production/power-loss durability. Не убирать flush ради latency. Same-origin redirect допускается контрактом; два dispatch не объявлять single-POST guarantee |
| #680 / catalog #671 | Graphify 0.9.124, 60 wheels, 40266561 B проверены и offline staged; 0.9.78 pinned Project Service — отдельный runtime scope | Ordinary actual installed route; staged wheels не installation PASS. Приём 0.9.78 не переносится на 0.9.124 |
| #671 catalog | PaperSearch 0.1.4 SDK compatibility prepared, 57 tools schema; Windows lock/wheels staged; LLDB 23.1.6 archives/transitives verified | Actual ordinary Windows receiving. Использовать исправленный PaperSearch config pin, superseded private variant не возвращать |
| #681 | Current wheel A/B synthetic MCP: invalid metric отказывает с сохранением 3 outputs, valid positive принят | Actual installed route; разные wheel digests при одной версии различать. Это не HFSS readonly full-physics ticket 1 |
| #624 / отдельные diagnostics | Published encoder owner совпал с 22 selected package files и positive обоих WSL modes; CodeGraph diagnostic-only patch подготовлен | Private encoder variant superseded; exact-owner Windows encoder qualification остаётся. CodeGraph сохраняет настоящий parser error, не alias relocation. Actual current deployment отдельно NOT_RUN |

Уже реализованное в published #671 d4b20539 не писать заново: #674 cbuild ring и #677 LLDB ранний exit — по два точных одинаковых файла; #669 secrets-recovery — одинаковые runtime/test blobs; #672 основные generator/manifest/release files и обе Serena catalog rows совпадают семантически. Whole catalogs различаются по другим providers — нельзя переносить их целиком ради Serena.

У #668 в #671 совпали 6 из 8 файлов; `managed_backend_install.go` и `state_read_beneath_root_windows.go` различаются. #668/#627 пересекаются по трём reader paths, все три различны. #671/#660 имеют 96 общих non-docs paths (78 same / 18 different), #671/#659 — 41 (26 / 15). Согласовать только реальные разные postimages и контракт владельца; whole-file overwrite и повторная реализация запрещены. Совпадение файлов не разрешает автоматически закрыть PR: сохранить unique tests/evidence, актуальный owner и integration decision.

Не включать в обязательный остаток: повтор уже принятого A01/strict8/CST/full Rust ordinary ради одинаковых цифр; восстановление старых receipts новыми запусками; новые fixture frameworks и постоянные VM/WSL; платные модели; широкую замену Go на Rust; «все пакеты latest»; новый общий REPL/pool; косметический shared helper refactor как gate для runtime acceptance. #678/#679 остаются независимыми маленькими упрощениями и не блокируют рабочий runtime. В #623 две ссылки на «единственный текущий execution plan» исправлены в пользу #664; исторические ссылки на закрытый #658 сохранены.

### 6. Полный действующий остаток и критерий завершения

**Таблица 6. Остаток, который нельзя потерять при сокращении истории.**

| Область | Точный открытый остаток |
|---|---|
| A / installed operations | Fresh actual installed state после временных Stop expiry; actual plain setup; предусмотренные Task.Run/logon/interactive recovery; ticket-specific SView/native npm/readiness/custody. Для legacy cleanup, stop-by-port (#659), dry-run, setup/watchdog, WeeklyRefreshSet, explicit removals и autorun OFF сопоставить **каждый** требуемый сценарий с его exact accepted receipt/source. Strict8 уже покрывает собственные Task create/delete/conflict/rollback и final autorun=false; не повторять их. Сценарий без подходящей квитанции остаётся unaccepted у #660/#671, а не исчезает из плана. Foreground-close не дорисовывает parent-close |
| B1 | Source20/Producer19 identity,12 original commands и actual compiled DATA приняты PASS/CLOSED; Root независимо подтвердил28 files / 32765 B,6 helpers,2 Products,4933 inputs и пустые issues. Приём outputs и Runtime13 metadata binding закрыты: четыре bound DATA-файла независимо сверены, binding `04dc6a1a…`, статус `BOUND_NOT_EXECUTED`. Следующая зависимость — review exact templates/driver без подмены candidate `reviewed=false`, штатные prepare/delivery и непокрытые mandatory criteria на выбранном source; полного functional/runtime PASS пока нет. Не повторять Producer/build/DATA receiving,717 и принятый CST на прежних входах. Current private source пока не public commit |
| B2 | Исторические PS5.1 ParserError, native Product/DATA tail NOT_RUN, original CreateProcess failure/unknown original OS error и HELD сохраняются. B1 уже принят. Сохранить уникальную B2 cleanup-policy/test дельту; отдельно решить объявленную совместимость PowerShell 5.1 для того же build.ps1 blob, без повтора прежнего ParseError или двух Product build. Full build/vet/default/tagged API/CLI выполняются один раз на выбранном актуальном source, если соответствующих originals нет; не параллельно на b444 и1553 |
| B3 | Accepted native C/local pipe scope переиспользуется; commercial solver/installed route/full B этим не закрыты |
| B / platforms | Существующие Unix и ARM64 installation/update/cancel/recovery obligations сохраняются у своего platform owner в #664/#671. Windows compile не равен native runtime, Linux/amd64 PASS не равен ARM64. Сначала сопоставить уже принятые exact platform receipts; выполнять только непокрытый актуальный контракт. Existing Linux/Windows→WSL interrupted ownership/HOLD settlement — отдельный остаток; новую постоянную среду не создавать |
| B / driver и history disposition | У #664/#666 сохранить явное сопоставление historical Source13/materialization/template9315, preimage+patch, manifest, TestMap/TestSource, Git controls, P2/private inputs и late-reader negative с **одним** выбранным current driver. Действующий обязательный контракт принимается по совместимым exact originals; устаревший driver не порождает повторную qualification. Неполученные historical originals остаются UNKNOWN с указанным исходным owner/scope и не превращаются автоматически в blocker независимого current source. Current source change требует только затронутых + обязательных gates, не полного повторения всех исторических экспериментов |
| C / #631 | Existing 14 files / 145157 B combined fixture: actual protected-close mask 7 + malformed Release out.size=47; exact existing E-vendor/runtime profile и один адресный root/two subcases. Natural FreeLibrary failure GT2 UNKNOWN; safe real scenario не заменять controlled FALSE. Old-v6 originals не найдены только в проверенных retained scopes; искать адресно в известных непроверенных, новый run старые bytes не заменит |
| C / stop compatibility | При получении old-v6 originals сохранить три договора отдельно: explicit stop после pre-cancelled observers, natural final reply/exit 0 и lifetime context cancel. Raw Go/Rust exit (исторически 1/0), primary cancellation и original closure — разные поля; не нормализовать в единый exit 0. Договор settlement: original_job_exited OR (members_exited AND accounting_known), с исходными deadlines/joins/file-close records; active=0 при unknown accounting не доказательство. Current Product adoption зависит от явно согласованного внешнего контракта, не одного benchmark |
| C / test lifetime | [`beginOwnedIO:29–54`](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/go/io_lifecycle_windows_test.go#L29-L54) остаётся отдельным bounded-wait/cleanup риском; GT3 два EOF callers уже исправлены/квалифицированы. Не повторять/переименовывать закрытые GT3 как новое исправление |
| Reader | #668 POSIX final `Openat` может блокировать на FIFO до проверки regular-file type; источник подтверждён, runtime NOT_RUN, существовало до #668 и в #627/base. Минимальная правка и targeted refusal/closure в existing owner. Совместить Windows custody/POSIX семантику без downgrade; interrupted WSL HOLD settlement отдельно |
| Rust reader adoption | Caller caps 1 MiB versus backup 16 MiB, digest rules, ctx cancellation, root-path/platform, typed absence и failed-close custody не эквивалентны автоматически. Go FFI adapter отсутствует. До adoption остаются actual Rust native metadata/stat и CloseHandle failures и требуемые сочетания metadata+cleanup: injected close outcomes и 23 настоящих Go failures их не закрывают. Prepared Release size=47 fixture покрывает только свои два определённых subcases, не все native combinations. Эти различия согласуются у existing reader owner; экспериментальные PASS не подменяют Product contract |
| Tickets | Все 14 строк таблицы 3 остаются до собственных указанных критериев; #681 не заменяет ticket1, #682 не заменяет3/14, DebugMCP не заменяет GDB/LLDB, prepared ST wiring не заменяет actual two-client receiving |
| Source integration | Different-postimage intersections из §5; публикация только точных reviewed prepared variants в их существующих owners. Ремонт двух ссылок #623 завершён в `d9dd4fad`. Полные source/code gates для ещё не просмотренных PR/paths не объявлять выполненными |
| D | После обязательного функционального результата — своё итоговое review/security/compatibility/complexity по changed scope, предусмотренный external review после функциональных критериев без платных моделей и без автоматического запуска внешних review-ролей, actual publication existing PR и verified-owned trash cleanup. Сомнительные/unique данные и originals сохранять; trash не опустошать |

Завершение всего плана требует закрытия каждой применимой строки этой таблицы и таблицы 3 либо явно принятого решения о пределах/отсрочке в существующем owner. Ограниченный PASS остаётся полезным завершённым результатом даже когда общий A–D ещё открыт. Новый запуск выбирается только по оставшейся неопределённости и после повторного использования существующих оригиналов.

### 7. Реестр всех 43 PR с точными ссылками

**Таблица 7. Полный портфель; head и base — точные commit URLs с момента снимка.** Все строки Draft. Группа описывает ответственность, не заменяет зависимость по base. Полные названия, formal reviews, сопоставления blobs и детали происхождения находятся в [portfolio audit](../../docs/modernization/verification/consolidated-audit-20261201/pr_inventory.md). `pr_inventory_compact.json` — сохранённый локальный audit input с полным path inventory; он не включён в публикацию трёх Markdown отчётов.

| № | Группа / PR и ответственность | Head | Base |
|---|---|---|---|
| 1 | План/измерение/конвейер: [#623](https://github.com/applicate2628/mcp-local-hub/pull/623) — docs: cross-platform Rust roadmap, COM boundaries and targeted Python reduction | [ab0207e2](https://github.com/applicate2628/mcp-local-hub/commit/ab0207e23911683cbbb7e422229ffaad52040d4c) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 2 | План/измерение/конвейер: [#624](https://github.com/applicate2628/mcp-local-hub/pull/624) — perf(cmaketrace): retain bounded records and qualify terminal cancellation | [ff6542da](https://github.com/applicate2628/mcp-local-hub/commit/ff6542daba2d139024fe4dc0fb86a6a1be14255b) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 3 | План/измерение/конвейер: [#626](https://github.com/applicate2628/mcp-local-hub/pull/626) — test(perf): relay workload and executable-size control before Rust migration | [e1c989b8](https://github.com/applicate2628/mcp-local-hub/commit/e1c989b8d2eb59db6e600536179902064db97df8) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 4 | План/измерение/конвейер: [#628](https://github.com/applicate2628/mcp-local-hub/pull/628) — fix(status): observe Windows process identity and RSS through one handle | [ffd49b26](https://github.com/applicate2628/mcp-local-hub/commit/ffd49b26724ccdb372ad458107be6b8802c2adb3) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 5 | План/измерение/конвейер: [#664](https://github.com/applicate2628/mcp-local-hub/pull/664) — test: preserve package isolation and qualify GUI helper ownership | [072e1259](https://github.com/applicate2628/mcp-local-hub/commit/072e1259c7a9ab580ec549f968040c8454dcc0be) | [ffd49b26](https://github.com/applicate2628/mcp-local-hub/commit/ffd49b26724ccdb372ad458107be6b8802c2adb3) |
| 6 | План/измерение/конвейер: [#665](https://github.com/applicate2628/mcp-local-hub/pull/665) — test(api): validate helper roles before creating package fixtures | [a6823863](https://github.com/applicate2628/mcp-local-hub/commit/a68238635c26522a0ae0aa65e2489d9ceac05a8a) | [f78059f5](https://github.com/applicate2628/mcp-local-hub/commit/f78059f582ea0bef8f2b1cd2adc89c18ff0cac82) |
| 7 | План/измерение/конвейер: [#666](https://github.com/applicate2628/mcp-local-hub/pull/666) — test(cli): bind helper admission and caller state before package setup | [15bd59a7](https://github.com/applicate2628/mcp-local-hub/commit/15bd59a7cd2f0a5a4495215eb8f5dcf3c20a54d4) | [f78059f5](https://github.com/applicate2628/mcp-local-hub/commit/f78059f582ea0bef8f2b1cd2adc89c18ff0cac82) |
| 8 | План/измерение/конвейер: [#667](https://github.com/applicate2628/mcp-local-hub/pull/667) — fix(perftools): bound discovery probes and isolate stdout fixture | [312c3e7a](https://github.com/applicate2628/mcp-local-hub/commit/312c3e7a0237a589cbafb896732fd6be4130d4d2) | [f78059f5](https://github.com/applicate2628/mcp-local-hub/commit/f78059f582ea0bef8f2b1cd2adc89c18ff0cac82) |
| 9 | Rust/reader: [#625](https://github.com/applicate2628/mcp-local-hub/pull/625) — spike(rust): qualify process-owner lifecycle, launch context and native failures | [a2dd0ee8](https://github.com/applicate2628/mcp-local-hub/commit/a2dd0ee8ced2ab06a7940ad544cd48d8aa231e39) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 10 | Rust/reader: [#644](https://github.com/applicate2628/mcp-local-hub/pull/644) — spike(rust): observe original process identity while retaining ownership | [f211482c](https://github.com/applicate2628/mcp-local-hub/commit/f211482c735ffd1b37a733f57f809aff6fe6fce2) | [a2dd0ee8](https://github.com/applicate2628/mcp-local-hub/commit/a2dd0ee8ced2ab06a7940ad544cd48d8aa231e39) |
| 11 | Rust/reader: [#631](https://github.com/applicate2628/mcp-local-hub/pull/631) — spike(ffi): qualify versioned original-process identity across Go and Rust | [cfd43402](https://github.com/applicate2628/mcp-local-hub/commit/cfd43402251b5840a0271ac7b67fb2cc037b8972) | [f211482c](https://github.com/applicate2628/mcp-local-hub/commit/f211482c735ffd1b37a733f57f809aff6fe6fce2) |
| 12 | Rust/reader: [#627](https://github.com/applicate2628/mcp-local-hub/pull/627) — spike(rust): anchored verified file reader with native replacement and cap tests | [f8a40d56](https://github.com/applicate2628/mcp-local-hub/commit/f8a40d56c22f2b864e19583b926a000e557d2c46) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 13 | Rust/reader: [#668](https://github.com/applicate2628/mcp-local-hub/pull/668) — fix(api): retain reader close failures and consume handles once | [6e165215](https://github.com/applicate2628/mcp-local-hub/commit/6e1652156130f77c4cda2b17dfa92209881064fd) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 14 | Serena preparation/migration: [#632](https://github.com/applicate2628/mcp-local-hub/pull/632) — fix(serena): discover UV from the qualified execution PATH | [fd2d8969](https://github.com/applicate2628/mcp-local-hub/commit/fd2d8969392a402c9826288d3d614de9f8d4ff31) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 15 | Serena preparation/migration: [#635](https://github.com/applicate2628/mcp-local-hub/pull/635) — test(serena): build a source-issued native qualification publisher | [81d84cc8](https://github.com/applicate2628/mcp-local-hub/commit/81d84cc80096ddba216b482e9fb9601a1728bfc6) | [fd2d8969](https://github.com/applicate2628/mcp-local-hub/commit/fd2d8969392a402c9826288d3d614de9f8d4ff31) |
| 16 | Serena preparation/migration: [#643](https://github.com/applicate2628/mcp-local-hub/pull/643) — fix(serena): retain original owners through install and cleanup | [85a0f021](https://github.com/applicate2628/mcp-local-hub/commit/85a0f021a1e267b35645af5019c2591cabb1e86e) | [81d84cc8](https://github.com/applicate2628/mcp-local-hub/commit/81d84cc80096ddba216b482e9fb9601a1728bfc6) |
| 17 | Serena preparation/migration: [#649](https://github.com/applicate2628/mcp-local-hub/pull/649) — fix(serena): bind qualification home to the owned directory | [a4274b4e](https://github.com/applicate2628/mcp-local-hub/commit/a4274b4e6902c508a0a99a86b9c7c7bd1bad8d7c) | [85a0f021](https://github.com/applicate2628/mcp-local-hub/commit/85a0f021a1e267b35645af5019c2591cabb1e86e) |
| 18 | Serena preparation/migration: [#637](https://github.com/applicate2628/mcp-local-hub/pull/637) — test(serena): run positive migration fixtures through real preparation | [123858ef](https://github.com/applicate2628/mcp-local-hub/commit/123858ef8292aceb86d8ca7ef71d4e4dea1fec91) | [a4274b4e](https://github.com/applicate2628/mcp-local-hub/commit/a4274b4e6902c508a0a99a86b9c7c7bd1bad8d7c) |
| 19 | Serena preparation/migration: [#646](https://github.com/applicate2628/mcp-local-hub/pull/646) — fix(serena): prefer qualified system Python discovery | [737b34cf](https://github.com/applicate2628/mcp-local-hub/commit/737b34cfee891c40032db1b887f766f5481d65a4) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 20 | Serena preparation/migration: [#647](https://github.com/applicate2628/mcp-local-hub/pull/647) — fix(serena): own Windows Git subprocess environment | [61c02022](https://github.com/applicate2628/mcp-local-hub/commit/61c02022035d9076626d1cfbdae2d9d211f0dc75) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 21 | Serena preparation/migration: [#650](https://github.com/applicate2628/mcp-local-hub/pull/650) — fix(serena): preserve qualification bindings and request budgets | [15bd6d6e](https://github.com/applicate2628/mcp-local-hub/commit/15bd6d6ec25761b6bd8601ef80e7f7396829b624) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 22 | Serena preparation/migration: [#653](https://github.com/applicate2628/mcp-local-hub/pull/653) — fix(serena): validate TCP query budgets, Windows headers and IPv6 zones | [d6f7500e](https://github.com/applicate2628/mcp-local-hub/commit/d6f7500e3fc0a39bf0776f658cd0742c7a41f58f) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 23 | Serena preparation/migration: [#654](https://github.com/applicate2628/mcp-local-hub/pull/654) — fix(serena): receive Ready readback with its original byte bound | [fae2b3d5](https://github.com/applicate2628/mcp-local-hub/commit/fae2b3d5f3b7f2034397c313d201ac08504d53c8) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 24 | Serena preparation/migration: [#655](https://github.com/applicate2628/mcp-local-hub/pull/655) — fix(serena): settle preparation before canceling work context | [b66fa127](https://github.com/applicate2628/mcp-local-hub/commit/b66fa1273ad190344b5dec39e4d9dcf43785e293) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 25 | Serena preparation/migration: [#661](https://github.com/applicate2628/mcp-local-hub/pull/661) — test(cli): require semantic Serena conflict validation failures | [7e9c1150](https://github.com/applicate2628/mcp-local-hub/commit/7e9c11501b9f28ad25fe9104f2259313377a02bf) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 26 | Runtime/интеграция: [#629](https://github.com/applicate2628/mcp-local-hub/pull/629) — fix(relay): bound responses and preserve negotiated session ownership | [21e42037](https://github.com/applicate2628/mcp-local-hub/commit/21e42037976be8d9f35a85df222631ff2effbd65) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 27 | Runtime/интеграция: [#657](https://github.com/applicate2628/mcp-local-hub/pull/657) — test(windows): issue a native canonical command Product fixture for RunV5 | [4db9eed4](https://github.com/applicate2628/mcp-local-hub/commit/4db9eed47ec7c2c6af806dc158eae4b60d9a207b) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 28 | Runtime/интеграция: [#659](https://github.com/applicate2628/mcp-local-hub/pull/659) — fix(api): preserve unknown port observations in stop decisions | [8fc01c8d](https://github.com/applicate2628/mcp-local-hub/commit/8fc01c8d0752c5fd01fce3078bdfcc289a0e1292) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 29 | Runtime/интеграция: [#660](https://github.com/applicate2628/mcp-local-hub/pull/660) — fix(scheduler): preserve task query results and hidden lookups | [f542c85f](https://github.com/applicate2628/mcp-local-hub/commit/f542c85fe32412210b235ee98207000abdef297a) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 30 | Runtime/интеграция: [#663](https://github.com/applicate2628/mcp-local-hub/pull/663) — fix(archguard): preserve baseline ownership after route extraction | [028ea1b3](https://github.com/applicate2628/mcp-local-hub/commit/028ea1b37c6bf13c4a798320aa7476721017e211) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 31 | Runtime/интеграция: [#669](https://github.com/applicate2628/mcp-local-hub/pull/669) — fix(api): retain secrets recovery lock release failures | [9566953d](https://github.com/applicate2628/mcp-local-hub/commit/9566953d00ba509686caff50ff050bad405731ce) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 32 | Runtime/интеграция: [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) — Windows installer updates and clean recovery | [d4b20539](https://github.com/applicate2628/mcp-local-hub/commit/d4b20539420e2e5f6abb839819a4a797482a257a) | [8d31c8ab](https://github.com/applicate2628/mcp-local-hub/commit/8d31c8abdd88468ee1b5b1a6ac102c8f25327611) |
| 33 | Runtime/интеграция: [#672](https://github.com/applicate2628/mcp-local-hub/pull/672) — fix(serena): pin 2.1.1.dev0 in the bundled catalog | [2a8bb770](https://github.com/applicate2628/mcp-local-hub/commit/2a8bb770329468d8d209205524ebf1e76fdc72f1) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 34 | Debugger/производительность: [#673](https://github.com/applicate2628/mcp-local-hub/pull/673) — fix(gdb): bound startup, command I/O and native shutdown | [56978213](https://github.com/applicate2628/mcp-local-hub/commit/56978213d22ec05430a4329efe0d9cc50b85ffea) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 35 | Debugger/производительность: [#674](https://github.com/applicate2628/mcp-local-hub/pull/674) — perf(cbuild): retain saturated command output in a bounded ring | [3fdb7c6d](https://github.com/applicate2628/mcp-local-hub/commit/3fdb7c6df417b49c82ef49185afda5f799d86e6a) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 36 | Debugger/производительность: [#675](https://github.com/applicate2628/mcp-local-hub/pull/675) — Bound memory for diagnostic report previews | [9fe44b94](https://github.com/applicate2628/mcp-local-hub/commit/9fe44b94881671c8bb72dcd8b67dc16d1a73539d) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 37 | Debugger/производительность: [#676](https://github.com/applicate2628/mcp-local-hub/pull/676) — Parse only the requested Hub log tail | [6557d9f5](https://github.com/applicate2628/mcp-local-hub/commit/6557d9f5ec9f9a29f34a6536179137589b303348) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 38 | Debugger/производительность: [#677](https://github.com/applicate2628/mcp-local-hub/pull/677) — Report when LLDB exits before opening its port | [f0792db6](https://github.com/applicate2628/mcp-local-hub/commit/f0792db6fc406ff0d2aa2a07736e258b69a19006) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 39 | Независимые helpers/receivers: [#678](https://github.com/applicate2628/mcp-local-hub/pull/678) — Share CMake delimiter scanning between vcpkg readers | [d996d8c7](https://github.com/applicate2628/mcp-local-hub/commit/d996d8c7b68497f79dded3173427d4bb42a3e979) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 40 | Независимые helpers/receivers: [#679](https://github.com/applicate2628/mcp-local-hub/pull/679) — Share the PNG-in-ICO writer for branding and tray icons | [e1d06433](https://github.com/applicate2628/mcp-local-hub/commit/e1d06433aa0d52a4031c95b98faa41bb7aaea776) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 41 | Независимые helpers/receivers: [#680](https://github.com/applicate2628/mcp-local-hub/pull/680) — Support the pinned Windows Graphify launcher in Project Service | [0aeb20de](https://github.com/applicate2628/mcp-local-hub/commit/0aeb20de3dca9b216a7bfa7299ee14c5bf8dc233) | [d4b20539](https://github.com/applicate2628/mcp-local-hub/commit/d4b20539420e2e5f6abb839819a4a797482a257a) |
| 42 | Независимые helpers/receivers: [#681](https://github.com/applicate2628/mcp-local-hub/pull/681) — Reject invalid HFSS mesh exports before replacing artifacts | [72c1b6c8](https://github.com/applicate2628/mcp-local-hub/commit/72c1b6c8905b1ef085349b4671edcdd988aae939) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |
| 43 | Независимые helpers/receivers: [#682](https://github.com/applicate2628/mcp-local-hub/pull/682) — Make unattended orphan cleanup preview-only | [8cfbd695](https://github.com/applicate2628/mcp-local-hub/commit/8cfbd695481e0c15b15cf434f64be8466c222bc2) | [b74b15b7](https://github.com/applicate2628/mcp-local-hub/commit/b74b15b7d85516cc75779b09484c0f7f24908f15) |

Base chains: `#625 → #644 → #631`; `#632 → #635 → #643 → #649 → #637`; `#628 → #664 → #665/#666/#667`; `release-0.4.66-source → #671 → #680`. Остальные PR опираются на зафиксированный master, но приём потребителем всё равно зависит от выбранного конечного source. Одно совпадение parent SHA не доказывает полноту functional acceptance.

### 8. Источники и границы аудита

**Таблица 8. Опорные источники.** Private/local evidence обозначено прямо; несуществующие public commit URLs для него не создаются. Сопроводительные Markdown отчёты относятся к тому же существующему PR #664; private receipts и локальный JSON сохраняют своё явно указанное происхождение.

| № | Источник | Что устанавливает |
|---|---|---|
| 1 | [Текущий public canonical plan](https://github.com/applicate2628/mcp-local-hub/blob/072e1259c7a9ab580ec549f968040c8454dcc0be/.plans/2026-11/open-pr-integration-20261117.md); latest local continuation v34 `2026-12-01T16:30:52.769531Z`, A01 v31 и latest plan 16:45 UTC | Разделение старой истории и текущих prepared/accepted/pending результатов; exact private receipt references |
| 2 | [Portfolio audit](../../docs/modernization/verification/consolidated-audit-20261201/pr_inventory.md), retained local `pr_inventory_compact.json`, 43 exact tuples таблицы 7 | 5808 delta rows; #664 3791 paths восстановлены полным recursive-tree comparison при API `/files` cap, обе trees non-truncated; 49 paths вне docs/.plans. Formal reviews и overlap; не полный line-by-line audit |
| 3 | [Pipeline audit](../../docs/modernization/verification/consolidated-audit-20261201/pipeline_audit.md); [#666 CLI migration source](https://github.com/applicate2628/mcp-local-hub/blob/15bd59a7cd2f0a5a4495215eb8f5dcf3c20a54d4/internal/cli/migrate_serena_test.go); [Serena preparation](https://github.com/applicate2628/mcp-local-hub/blob/15bd59a7cd2f0a5a4495215eb8f5dcf3c20a54d4/internal/api/serena_preparation_assembly.go); [CST native receiving](https://github.com/applicate2628/mcp-local-hub/blob/15bd59a7cd2f0a5a4495215eb8f5dcf3c20a54d4/internal/daemon/cst_direct_frontend_e2e_windows_test.go) | B mandatory commands/names, реальные dependencies/caller bounds, three stderr cases, native C gate. Обновлённый pipeline report снимает прежний identity gap: current private Source20, original control и actual compiled-output DATA приняты; full regression/runtime acceptance остаётся открытым |
| 4 | [Native audit](../../docs/modernization/verification/consolidated-audit-20261201/native_audit.md); [RUST qualification README](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/verification/zero-presence-qualification-20261201/README.md); [source-and-qualification.json](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/verification/zero-presence-qualification-20261201/source-and-qualification.json); [ordinary JSONL](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/verification/zero-presence-qualification-20261201/ordinary-full-20261201.jsonl) | Combined RUST01/02, независимая проверка 576 сохранённых events, source/current scope, все C residuals |
| 5 | [#668 POSIX reader](https://github.com/applicate2628/mcp-local-hub/blob/6e1652156130f77c4cda2b17dfa92209881064fd/internal/api/state_read_beneath_root_posix.go#L110-L140); [#627 Windows custody](https://github.com/applicate2628/mcp-local-hub/blob/f8a40d56c22f2b864e19583b926a000e557d2c46/internal/api/state_read_beneath_root_custody_windows.go); [#627 common errors](https://github.com/applicate2628/mcp-local-hub/blob/f8a40d56c22f2b864e19583b926a000e557d2c46/internal/api/state_read_beneath_root_common.go) | FIFO source defect и absence/custody совместимость; точное место POSIX defect: final Openat строка 119, type check 126–132, ctx check 140 |
| 6 | Все 14 исходных bug tickets таблицы 3 и `mcphub_codex_final_reviewed_prompt_ru.md`, прочитанные из текущего bug inbox | Исходные симптомы, preserved rollback/custody, актуальные клиентские условия; не автоматическое доказательство причины |
| 7 | [Исходный #623 roadmap](https://github.com/applicate2628/mcp-local-hub/blob/ab0207e23911683cbbb7e422229ffaad52040d4c/docs/modernization/plans/rust-independent-execution-plan-2026-11-12.md); [ремонт d9dd4fad](https://github.com/applicate2628/mcp-local-hub/commit/d9dd4fadabe4b968a540e630d3e9f48c10326a8b); [закрытый #658](https://github.com/applicate2628/mcp-local-hub/pull/658) | Исходный срез содержит две устаревшие ссылки; в #623 обе исправлены на текущий план #664, исторические ссылки на закрытый #658 сохранены |

Границы самостоятельного аудита: portfolio — все 43 PR metadata/files/reviews; выборочное чтение runtime/helper diffs #682/#681/#680/#679/#678/#677/#676/#675/#674, targeted pipeline #664–#667 и Serena receiving, native #625/#644/#631/#627/#668. Source17/Source20/raw native и installed acceptance переиспользуют конкретно указанные сохранённые originals/Root receipts; новые тесты не выполнялись. Не прочитанные целиком runtime paths и неполученные private artifacts остаются непроверенными, даже если их owner есть в полном реестре.
<!-- current-consolidation-20261201:end -->

## История и исходные квитанции

Текущий порядок работ задан разделом выше. Ниже без изменения сохранены прежние записи, включая исходные FAIL и UNKNOWN; их формулировки «текущий» относятся к указанным в них датам. Реестр PR выше зафиксирован до этой документальной публикации.

<details>
<summary>История до объединения 1 декабря 2026 года</summary>

<!-- full-v6-closure-and-preparation-20261128:start -->

## Контрольная точка приёмки Source12 — 29 ноября 2026

**Точный Source12 принят и опубликован; четыре тестовых исправления прошли адресную проверку: 8 корневых тестов API в каждом из двух режимов. Полная приёмка остаётся открытой:** PASS обеих обязательных команд ещё не получен, 44 обязательных наблюдения не квалифицированы, проверка ожидаемого отказа не выполнена.

Source — набор исходников; API — программный интерфейс; CLI — интерфейс командной строки; PR — запрос на включение изменений; stderr — поток ошибок. PASS/FAIL/SKIP/UNKNOWN — успех/ошибка/пропуск/неопределённость; CLOSED — подтверждённое завершение исходных процессов и потоков в указанной области. DATA — доказательства; ACK — подтверждение приёма вывода. Default — без тега; tagged — с `test_state_path_env`.

### Оглавление

1. [Source и исправления](#1-source-и-исправления)
2. [Результаты и ограничения](#2-результаты-и-ограничения)
3. [Полная приёмка и ожидаемый отказ](#3-полная-приёмка-и-ожидаемый-отказ)
4. [История, ресурсы и остаток](#4-история-ресурсы-и-остаток)

### 1. Source и исправления

[Опубликованный commit PR666](https://github.com/applicate2628/mcp-local-hub/commit/ac5fc23b75963c1b5a28294cbda5bdb90db8d893): `ac5fc23b75963c1b5a28294cbda5bdb90db8d893`; tree `150e7f079b0133d9436f8bc03f4256b3be1ef195`; единственный parent `a81628ec65cd2d1946ff00dd6cd2b44725166a70`.

Независимая приёмка подтвердила **4891 файл / 225267918 B**: четыре выхода фиксации проверены, SHA/Git-карты согласованы для каждой записи, индекс равен независимо восстановленному публичному индексу. Четыре изменённых тестовых файла — **84983 B, +159 B** относительно parent; 4887 файлов неизменны. Публичное дерево и тексты четырёх файлов проверены.

Таблица 1. Причины исправлений.

| Область | Исправление |
|---|---|
| Два теста планирования установки | Для `TestDefaultInstallScopeUnchanged` и глобальной установки без daemon подключена существующая функция `preparePreflightBinaryChecks(t)`, которая готовит продуктовые образы. Проверки образа сохранены. |
| Общая тестовая конфигурация W10 | Нейтральное имя `w10-fixture` соответствует общему сценарию без дополнительных условий Serena. Исходная конфигурация Codex содержит ожидаемый `tool_timeout_sec = 45`. |
| Synthetic receiving | Имена и ожидаемый Server согласованы. Настоящий перенос stdio→HTTP сохраняет настройки; отсутствующий исходный timeout давал 0 против 45 и конфликт предусловия. |

Реальная запись файла, managed registration, журнал, проекция, события, проверяемые условия и счётчики сохранены. Production-код и бюджеты не менялись. Произвольное несовпадение прежнего timeout и manifest не проверено и не устранено.

### 2. Результаты и ограничения

Таблица 2. Фактические результаты продолжения.

| Запуск | Результат и область |
|---|---|
| Stage63 | **8 выбранных корневых тестов API в default + те же 8 в tagged: PASS/CLOSED.** Это адресный прогон четырёх исправленных файлов. |
| Commit25 / push19 | PASS/CLOSED; Source опубликован в существующем Draft PR666. |
| Stage61 | FAIL/CLOSED на подготовке из-за отсутствующих модулей; тесты не исполнялись. |
| Stage62 | **FAIL/CLOSED**. Default: 7 PASS / 1 FAIL; tagged NOT_RUN. Ошибка synthetic receiving и её исправление сохранены. |
| Producer7 | Прежний PASS/CLOSED относится к композиции a816; он не квалифицирует новый Source12 и новые продуктовые образы. |
| Полный r11 | **FAIL/UNKNOWN** на прежнем Source; default завершился ошибкой, tagged NOT_RUN. Позднее подтверждение физического завершения не переоценивает полный результат. |
| Изолированные ACK-сценарии | 9 PASS; runtime не изменялся. Причина фактического отказа r11 ими не установлена. |

Диагностическая приёмка API r11 — DATA PASS при исходном API FAIL/CLOSED, без приёмки всего запуска. Сумма округлённых длительностей 2005 завершённых корневых тестов — 298,82 с; семь failed roots дали 0,08 с. Это не точное общее время. Длительность незавершённых `PriorStartedHistory` и `/ready` — **UNKNOWN**: panic `0s` не является измерением. Вложенные длительности не складываются с родительскими. Стек `FlushFileBuffers` при timeout 5m показывает место прерывания, но не доказывает отдельное зависание или единственную дисковую причину.

Доказательства этого среза: [описание пакета](../../docs/modernization/verification/acceptance-final-completion-20261129/README.md) и [карта оригиналов и контрольных сумм](../../docs/modernization/verification/acceptance-final-completion-20261129/source-bindings.json). Карта связывает исходные ошибки, исправления, проверки, принятый Source и ACK-доказательства. Публикация пакета принимается отдельно.

### 3. Полная приёмка и ожидаемый отказ

Обе команды и лимиты сохраняются дословно:

```bash
go build ./... && go vet ./... && go test -count=1 -timeout 5m ./...
go test -tags=test_state_path_env -count=1 -timeout 5m ./internal/api/ ./internal/cli/
```

Нужны **14 миграционных + 2 контрольных проверки канонического окружения + 3 API stderr + 3 CLI stderr** в каждом режиме: 22 на режим, **44 суммарно**. На Source12 полные команды пока NOT_RUN; адресный PASS их не заменяет.

Исторический argv — точные аргументы ожидаемого отказа — остаётся **UNIDENTIFIED**. Восстановленный сценарий с одним неверным SHA — **NOT_RUN**: после полных PASS/CLOSED его привязывают к тому же сохранённому образу API из namespace и отдельно проверяют ожидаемый отказ. Это не восстанавливает исторический argv.

### 4. История, ресурсы и остаток

Таблица 3. Исторические результаты сохраняют свою область.

| История | Состояние |
|---|---|
| 717 CLI-сценариев | **712 PASS + 5 SKIP**, 720 наблюдений / 4 запуска / 3 Source. Это историческая сводка. |
| Full-v6 | FAIL/CLOSED. |
| Старый отдельный full-v8 | UNKNOWN; отдельная попытка. |
| Producer5 / producer6 | PASS/CLOSED и FAIL/CLOSED соответственно, только для своих входов и запусков. |

[Предыдущий опубликованный срез](https://github.com/applicate2628/mcp-local-hub/blob/80660ea427128f8fff07ccf8fed51d40d6b7f639/.plans/2026-11/open-pr-integration-20261117.md) и пакеты восстановления сохранены. Новые результаты не переименовывают исторические FAIL/UNKNOWN.

Предложены **два ограниченных временных каталога на существующем томе R** для run/temp/namespace и рабочих копий кеша; границы и контрольные суммы предложения приведены в [пакете](../../docs/modernization/verification/acceptance-final-completion-20261129/source-bindings.json). **Новое размещение runtime ожидает решения пользователя и не применено.** Исходники, продуктовые образы и долговременные результаты остаются в согласованной D-области; установленные инструменты остаются на прежних местах. RAM-размещение, скорость и сохранность R после перезагрузки не доказаны.

Остались точные продуктовые образы и передача кеша; разрешённое размещение временных данных; обе полные команды PASS и 44 наблюдения; ожидаемый отказ; собственное ревью, публикация и приёмка ресурсов. Уникальное и неоднозначное сохраняется до принятой публикации. Ненужные копии перемещаются в trash после закрытия владельцев и отсутствия потребителей; trash не опустошается.

[Снимок ресурсов до публикации](../../docs/modernization/verification/acceptance-final-completion-receiving-20261129/resource-state.json) фиксирует три завершённые волны уборки: **2533 файла / 428204347 B**. Последняя волна — 989 копий / 99035746 B; перенос, контрольные суммы и отсутствие исходных папок проверены. Копии текущего пакета ожидают публикации и последнего использования; активные и удерживаемые материалы учитываются отдельно.

Оба PR остаются Draft; merge не выполнялся. Этот срез подготовлен для обновления отчёта и PR.

### Продолжение 30 ноября 2026: восстановлен доступ к Wave

Состав Source14/C55: 4892 файла, Producer10 PASS/CLOSED и Stage85 PASS/CLOSED; это подготовка, не полная квалификация. Исторические Source13/r13 и r12 сохраняют FAIL/UNKNOWN. Обе обязательные команды и 44 наблюдения остаются открытыми.

Последний r14/full-final-v7 был прерван аварийной перезагрузкой Windows 29 ноября в 17:07 UTC (Kernel-Power 41, EventLog 6008, bugcheck 0x50). Исходный parent сохранил running без terminal exit, outer и основной receipt отсутствуют по известным путям. Итог UNKNOWN_INTERRUPTED, причина системного сбоя UNKNOWN; кеш r14 не принимается. Новый прогон не запускался. Это не результат исполнения тестов и не доказательство корректного закрытия исходных владельцев.

Сохранён [объединённый пакет закрытых доказательств](../../docs/modernization/verification/acceptance-producer8-runtime-v5-20261129/README.md): 550 файлов / 104723490 B, base 416 и tail 158 восстановленных оригиналов. Его состав и исходные статусы не изменены. [Снимок границы r14](../../docs/modernization/verification/acceptance-producer8-runtime-v5-receiving-20261130/r14-interruption.json) сохраняет идентичность parent и наблюдение системного журнала. Файловая публикация и последующая уборка требуют успешного штатного gate и обратного чтения. Уникальные и UNKNOWN данные сохраняются.

Следующий шаг: локализовать причину исходного отказа code push21 без обхода gate, сохранить исправления C55 и новое закрытое продолжение Source14, затем выполнить обе исходные команды в пригодной изолированной среде. Не повторять успешный Producer10 без новой причины; прежний отдельный expected-refusal остаётся UNIDENTIFIED, а новый wrong-SHA сценарий NOT_RUN до 44 PASS.

**Публикационная подготовка Stage72: FAIL/CLOSED.** На записи пакета получен OSError 28 (D: без свободного места), commit/push не начаты. Основной receipt сохранил RUNNING, но original parent и четыре начатые команды с восемью читателями завершены; два исходных SHA последней команды отсутствовали, вновь измеренные SHA не подменяют их. Сохранена [квитанция отказа и уборки](../../docs/modernization/verification/acceptance-producer8-runtime-v5-receiving-20261130/stage72-disk-full.json). Все 19 неполных/точных воспроизводимых копий (1123012 B) перемещены в разрешённый временный trash после проверки префиксов оригинала; пустой apply-каталог также перемещён. Отчёт и оригинальный пакет не изменены.

Освобождено место переносом четырёх ранее принятых синтетических файлов (268435456 B) из обычного trash во временный trash, [квитанция](../../docs/modernization/verification/acceptance-producer8-runtime-v5-receiving-20261130/stage78-trash-relocation.json). Уникальное, рабочие исходники и UNKNOWN не перемещались; постоянного удаления не было. Для повторной полной сборки и регрессии свободного места ещё недостаточно.

### Диагностика публикации и исправленное представление, 30 ноября 2026

Stage87 PASS/CLOSED: четыре команды и восемь captures. Push21 локализован: три прежних синтетических password-sentinel в internal/api/register_test.go, точно присутствуют в публичной основе ac5. Push22: 19 находок в пяти архивных payloads; два тестовых заголовка, тестовый пароль и два полных тестовых пути имеют точные публичные beforeimages. [Координаты кода](../../docs/modernization/verification/acceptance-producer8-runtime-v5-receiving-20261130/push-code-diagnostic.json), [координаты архива](../../docs/modernization/verification/acceptance-producer8-runtime-v5-receiving-20261130/push-docs-diagnostic.json), [приёмка диагностики](../../docs/modernization/verification/acceptance-producer8-runtime-v5-receiving-20261130/stage87-disclosure-receiving.json).

Публичное представление архива содержит 551 файл (добавлена одна запись provenance). 19 синтетических occurrences представлены пятью явными ролями с точными ссылками на опубликованные тестовые исходники. Все 416 оригинальных identity tuples и 411 неизменённых binding rows сохранены; пять затронутых оригиналов восстановлены и побайтно проверены отдельно. [Граница редактирования](../../docs/modernization/verification/acceptance-producer8-runtime-v5-20261129/public-fixture-redaction.json). Сканер и policy не изменялись; исходный Push22 остаётся FAIL/CLOSED. Новый публичный результат требует штатной проверки передачи. Code push21 остаётся отдельным блокером, исходные C55 и все тестовые статусы не изменены.

D: после восстановления доступа наблюдалось около 1.45 GiB свободного места; один лишь закрытый donor Go-cache требует более 3 GB. Полный запуск не повторялся.

<!-- full-v6-closure-and-preparation-20261128:end -->
# План повышения качества и сокращения очереди PR mcp-local-hub

<!-- original-execution-preservation-20261128:start -->
<a id="original-execution-preservation-20261128"></a>
## Сохранены исходники исполнения, закрытая подготовка и границы Source — 28 ноября 2026, МСК

**Полная приёмка остаётся открытой.** Эта запись сохраняет проверяемые исходники и уже закрытые результаты подготовки. Текущий `original-literal-full-v6` запущен на точном Source727d; build и vet завершились успешно, default API получил exit 1 при подтверждённом завершении его процессов. Это ещё не итог всей команды и не PASS второй обязательной команды. Полный результат, причины отказов и последующие исправления будут получены отдельно, без изменения исторических оценок.

### Сохранённые материалы

| Пакет | Что сохранено | SHA-256 manifest |
|---|---|---|
| [Подготовка v6 и история отказов](../../docs/modernization/verification/original-v6-preparation-20261128/README.md) | Два закрытых этапа сборки helper; первоначальный Product v6 FAIL; отдельные исходные результаты публикации истории и позднего физического завершения; ограниченный поиск точной оставшейся проверки отказа | `adb9ce8eea030b7081b318994246a1e9c0c64c3fcf0306b78d3bc3a4a8e3c8bc` |
| [22 версии исходников исполнения](../../docs/modernization/verification/original-v6-sources-20261128/README.md) | 12 точных файлов и 10 прозрачных шаблонов, renderer, полная таблица замен, исходный templates manifest и ссылки на пять уже опубликованных точных входов | `dd0afe0ee27c9faf5d54ffb218a1b8fd39bf525f2a1da3d7659e9f25eafe750f` |
| [Source727d и восстановленная ветка #666](../../docs/modernization/verification/source727d-pr666-scope-20261128/README.md) | Полное сравнение 802 путей, контрольные суммы семи изменённых тестовых файлов, пятифайловая разница и границы применения результатов | `6e92a9324d8c43e851b67d26cc03a943877dccdbd5cb3187142b11055bde083d` |

Все 45 файлов этих трёх пакетов повторно прочитаны и проверены по контрольным суммам при переносе. Корневой исполнитель независимо восстановил из опубликованных форм все 22 исходника в памяти: **422939 байт, 18 заявленных подстановок, 22 из 22 SHA-256 и Git blob identities совпали**. Исходники при этой DATA-проверке не импортировались и не исполнялись; активные входы текущего полного запуска не читались. Renderer прочитан целиком. Параметры частной машины не встроены в публичные значения или закодированные defaults; для восстановления исторических байтов оператор явно предоставляет две описанные роли.

### Закрытые результаты подготовки

| Исходный этап | Результат и длительность | Область результата |
|---|---|---|
| `original-helper-inputs-v6` | PASS / CLOSED; 5 команд; 192.05456309998408 с | Независимое копирование закрытого кеша и сборка четырёх helper из точного Source727d; 3520 входных файлов проверены до и после каждой команды |
| `original-external-helper-inputs-v6` | PASS / CLOSED; 5 команд; 105.73429619998205 с | Подготовка и сборка исходных ext17 contained/canonical helpers; 3535 входов до и после; исполнение Product-тестов этим этапом не заявлено |
| `original-product-inputs-v6` | FAIL / CLOSED; 3 команды; 72.68212140002288 с | Две операции копирования завершились успешно; третий шаг отказал на проверке формы build date. Исходный FAIL сохранён, даже после отдельного исправления подготовки v7 |

В обоих успешных этапах получены исходные владельцы процессов, закрыты native handles и потоки, завершены исходные читатели, измерены captures. Эти факты подтверждают указанную сборку входов; из них не следует полная приёмка Go. Последующее исправление v7, его новый runtime probe, компиляция private inputs и композиция окончательного окружения имеют отдельные закрытые receipts и отдельный пакет сохранения.

### Почему ветке #666 нужна собственная проверка

Восстановленный `33eaf8af8fc46cb231f48c70f4775922393245b1` и тестируемый `727d66753814dc218e26d699e57402db2d13190a` различаются по **802 путям**: 306 изменены, 318 существуют только в Source727d, 178 — только в recovered33. Среди нетестовых Go-файлов 149 изменены, 62 существуют только в Source727d и 48 — только в recovered33. Только два из семи полных afterimages восстановленных коммитов совпадают с Source727d. Поэтому даже будущий PASS Source727d не будет приписан code branch #666.

Два исходных коммита 06/33 и их patches уже сохранены в [предыдущей капсуле](../../docs/modernization/verification/recovered-cli-commits-20261128/README.md). Для передачи именно этой цепочки в существующий #666 готовится проверка обеих обязательных команд на её фактических исходниках и fixture-контрактах. Native publication gate проверяет допустимость передачи Git objects и не исполняет Go regression tests. Внешний review, описанный в repository runbook после push, не вводит дополнительного pre-push разрешения; при его отсутствии состояние полного review будет явно отмечено.

### Неизменяемая история и остаток

Исторические 717 CLI-корней остаются отдельной совокупностью **712 PASS + 5 SKIP** разных исходных запусков. Первоначальный failed wrapper публикации этой истории сохраняет FAIL; его позднее физическое CLOSED не заменяет исходный результат, не открывает failed captures и не предоставляет нового допуска. Старые full-v8, full-v9 и остальные FAIL/UNKNOWN сохранены с действительной областью применения.

Точная идентичность последней согласованной expected-refusal проверки пока **NOT_RUN / UNRESOLVED**: ограниченный поиск по 25 исходным материалам не восстановил её команду и критерий. Уже выполненные другие отрицательные проверки её не подменяют. Остаток включает PASS обеих полных команд, 14 migration и два canonical control в обоих режимах, три исходных API stderr-сценария, дополнительные три CLI stderr-сценария, отдельную квалификацию code branch #666, принятие нового кеша после завершения его владельцев и итоговую очистку.

Прежние разделы единого отчёта, включая независимую работу A–D, сохранены побайтно: удаление только этой вставки возвращает предыдущие 238557 байт с SHA-256 `db48e6021110aa09699edbf83eaa7b8452f754d8c8c8f8bfbced645181af827a`. Слияние не выполнялось.
<!-- original-execution-preservation-20261128:end -->

<!-- original-source727d-recovered-20261128:start -->
<a id="original-source727d-recovered-20261128"></a>
## Точный исходный Source сохранён; подготовка окружения продолжается — 28 ноября 2026, МСК

[Капсула Source727d](../../docs/modernization/verification/original-source727d-recovery-20261128/README.md) сохраняет переход от уже опубликованного Source3ebe к точному `727d66753814dc218e26d699e57402db2d13190a`, tree `d959ed0a4f8ab02947aec7569f3c0535a3cff533`, 3509 файлов. Включены точный патч 27 test-файлов, явно параметризованный namespace-патч четырёх путей, исходные raw commit objects 0145/727d и полная before/after опись изменённых файлов. Все 111 hunks и 31 afterimage проверены как данные; полные Git trees совпали. Подробно разделены независимое native-восстановление, DATA-реконструкция и ещё не выполненная полная квалификация.

**Подготовка `original-helper-inputs-v6` завершена PASS/CLOSED:** пять команд за 192.05456309998408 с — независимое копирование закрытого кеша и сборка четырёх helper из точного727d. Все пять исходных владельцев и десять читателей завершены; контрольные суммы 3520 входов совпали до и после каждой команды. Parent SHA-256 `a32ddbdea1de36963d3c9b333543e9c79629034c68a5717b051620ef2ae08377`, execution `bf3fb41e16c11fecabd923749b4b43a76e085cd085f093ef786c860c14ea7d2c`. Это сборка входов; Go-тесты этим этапом не запускались.

**История 717 и два CLI-коммита уже опубликованы** на [`5e95aab6d9765701ec6c49ddcecc6cde3293eb65`](https://github.com/applicate2628/mcp-local-hub/commit/5e95aab6d9765701ec6c49ddcecc6cde3293eb65), tree `a6b284f8634c1595880421ea02371e2462d93854`; новая вершина #664 независимо прочитана через GitHub. Исходная native-команда публикации получила exit 0. Сопровождающий `cache-acceptance-push-20261128-v3` сохранил **FAIL**, поскольку своевременное присоединение одного читателя не было получено; дальнейшие шаги того запуска не выполнялись. Отдельная исходная квитанция позднего физического завершения имеет **CLOSED**: оба исходных reader joined, direct reaped, active zero, handles/pipes/captures closed. Её SHA-256 `53da30a4fd3bab5396ac544d6d508d583feea29a4877887f5415c752a22b8ae1`; исходный receipt `db1f650adb684f87a8ecaf4cc56551f65004b5e4415697dafff6ce8d4c9fb979`. Первоначальные FAIL/UNKNOWN не заменены PASS; failed captures не читались и новое разрешение из позднего закрытия не выводилось.

**Остаток:** получить отдельные fresh private publisher inputs и независимый native actor; выполнить 14 migration + 2 canonical controls в обоих режимах, три исходных API stderr-сценария и дополнительно три CLI stderr-сценария; получить PASS обеих неизменённых полных команд; восстановить точную идентичность оставшегося expected-refusal и выполнить его; закончить собственную приёмку, публикацию code-веток и безопасную очистку. Прежние full-v8/full-v9 и bootstrap HOLD сохраняются с исходной областью применимости. Ни слияние, ни готовность всей композиции не заявлены.
<!-- original-source727d-recovered-20261128:end -->

<!-- recovered-original-cli-history-20261128:start -->
<a id="recovered-original-cli-history-20261128"></a>
## Восстановлены исходные два коммита и история 717 CLI-корней — 28 ноября 2026, UTC

**Два ранее не найденных коммита восстановлены точно:** `06f77b3856e43ec5e8e3736123aedb896ae58817` и следующий `33eaf8af8fc46cb231f48c70f4775922393245b1`. Их исходные commit objects и полные patches сохранены в [капсуле восстановленных CLI-коммитов](../../docs/modernization/verification/recovered-cli-commits-20261128/README.md). Цепочка начинается от опубликованного #666 `5ad374eb60cadb8ad56ea167e3fb06edb44bdc18`; пересоздание исходных Git-идентичностей проверено. Это сохранение и восстановление кода, а не новая полная квалификация ветки. Продвижение кода #666 остаётся отдельным действием после необходимых gates.

**Исходная история 717 восстановлена и заново проверена как данные: 712 PASS + 5 SKIP.** [Полный ledger, parser, четыре исходных запуска на трёх ревизиях и квитанция DATA-проверки](../../docs/modernization/verification/historical-cli717-recovery-20261128/README.md) сохранены отдельно. Новый `historical-cli717-readback-v1` завершён PASS/CLOSED: parent 0.4083255 с, exit 0, `physical_complete=true`; execution SHA-256 `9152d690d4a3a61e4a5dd1ea132440a8c238af1dd07286b933a2705e41843d59`. Точный ledger SHA-256 `bd67d058b2fcbed6796a04411c31d0b44ce90b62fa73d1778d59bbbded537baf`. Product и Go-тесты в DATA-проверке не запускались; допуска к исходным Source/cache она не выдаёт.

**Отдельно восстановлены независимые исходные снимки.** `original-source-restore-v2` завершён PASS/CLOSED: девять команд, parent 47.3590603 с, exit 0; parent SHA-256 `665099615fc911e5db3eef74de7c28e06ea35fcece33d290f5d0439fb3268f20`, execution `890fecd2b2a4e7a1acf36b0d5f3fb7135518d7eeb32498c8610bd7f0965ac4e5`. Новые роли `source-original727d` и `source-original3ebe` имеют независимые Git-объекты, без alternates/hardlinks и зависимости от прежней конфигурации; каждый tracked-файл и пустой status проверены.

| Роль | Точный commit / tree | Файлов | SHA-256 полученного manifest |
|---|---|---:|---|
| Source для исходной полной приёмки | `727d66753814dc218e26d699e57402db2d13190a` / `d959ed0a4f8ab02947aec7569f3c0535a3cff533` | 3509 | `a3483e469b606fa297a4b33698cd22db7bf25493023f3117feeafb52bb9db5f1` |
| Исходный Product Source | `3ebe335a2f666a5279d7fafc31a6f4dc3feedff4` / `67c13b8fc1317b4fd60e3135a3eb8a376fe01817` | 3508 | `c63d8b13331a752c85c5e62f4c4ce0a2ee19cc0c129c83b4dd6ed99fbd944b46` |

Это приёмка восстановления файлов; новые build/full результаты здесь не заявлены. Исходные working tree и cache при восстановлении не читались. Старый `original-source-restore-v1` Bootstrap HOLD/UNKNOWN и прежний full-v9 Source/cache postclosure NOT_RUN сохраняются отдельно. Публичная воспроизводимая дельта полного Source ещё готовится.

Оба первоначальных адресных FAIL и незавершённое наблюдение корня сохранены. Последующие PASS на других ревизиях не превращают историю в один полный успешный прогон. **Полная приёмка остаётся открытой:** окончательный Source, текущий CLI inventory и безопасный cache handoff, 14 migration + 2 canonical controls в обоих режимах, обе обязательные полные команды, три stderr-сценария и исходный оставшийся expected-refusal control ещё требуют собственных результатов.

Прежние утверждения об отсутствии двух объектов и неполученной истории ниже относятся к более раннему поиску в тогда доступной области. Они сохранены как история; новая найденная область и полученные байты описаны в двух капсулах выше. Весь прежний отчёт на опубликованном `513898c2029fb29dd7f15ce3598f518e42666f7b`, включая независимое продолжение A–D и старые full-v8/full-v9 FAIL/UNKNOWN, сохранён побайтно удалением только этой вставки. Слияние не выполнялось.
<!-- recovered-original-cli-history-20261128:end -->

<!-- cache-acceptance-recovery-20261128:start -->
<a id="cache-acceptance-recovery-20261128"></a>
## Восстановление Source4 и полной приёмки — 28 ноября 2026, UTC

**Полная приёмка остаётся открытой.** Сохранён воспроизводимый Source4 `4ac73379a10e09766fe8274a129129a2b565f757`, tree `5b24c5f32541316bb8d24ad75a306c250b14b0b3`, единственный parent e66: 3867 tracked-файлов, пять изменений только тестовых fixtures. [Точный патч, исходный commit object, manifest и разбор](../../docs/modernization/verification/cache-acceptance-recovery-20261128/README.md). Текущие независимые A–D изменения #664 сохранены.

Повторно прочитаны закрытые исходные результаты `focused-v1`: **24 CLI + 4 API root PASS, без FAIL/SKIP**, четыре команды с полученными native owners/readers; execution `bd0c2a5c7bb8098a8935959f7086fb512c4cf5943cb40df1164b6878b1987b49`. Это адресная приёмка Source4, не полный CLI/API и не квалификация публичных HEAD. Исторические **717 = 712 PASS + 5 SKIP** разных ревизий не объявляются восстановленным полным прогоном; соответствие текущему inventory остаётся UNRESOLVED. Два отсутствующих commits `33eaf8af8fc46cb231f48c70f4775922393245b1` и `06f77b3856e43ec5e8e3736123aedb896ae58817` не восстановлены.

Новая коррекция native DWORD error прошла проверку ожидаемого отказа `pwsh-highbit-refusal-v2`: **FAIL / CLOSED_PRESTART_FAIL**, parent exit 1, `physical_complete=true`, ребёнок не создан и не исполнялся; captures/readers не создавались. Parent `3005b897df93cc7c70ca1c917683ed937971bb96229faa894e7e1bf85a6946c0`, execution `cd7c448f1c3cf337e13e4ad77001c6692627e639624f70ede09cd8a9b08d1562`. Этот полученный отказ не является успешным запуском runtime. `controller-finish-v3` сохраняет отдельный canonical-manifest command FAIL при physical CLOSED.

Отдельный `helper-observation-v2` дал **PASS** трёх расположений helper при неизменённом лимите 10 с; Source не менялся. Он не заменяет canonical-root/full приёмку. `runtime-and-helper-observation-v1` сохраняет отдельный **FAIL** по сроку runtime inventory 180 с при закрытых исходных владельцах; частный успех первой команды не меняет этот исход.

Новый `runtime-readback-v2` получил отдельный **PASS** сохранённого runtime: 1276 файлов / 52 каталога / 310287418 байт совпали с manifest; native probe PowerShell 7.7.0 / .NET 11.0.0 завершён. Это не Product/full-suite приёмка. Исходники исправленного controller и observer, а также переносимый runner-шаблон с проверяемым восстановлением точных исполненных байтов сохранены в капсуле; частные планы и captures не опубликованы.

`canonical-controller-build-v1`, `pwsh-probe-v1` и `serena-product-inputs-v1` сохраняют UNKNOWN с неполученным terminal parent exit. Прежние full-v8/full-v9 FAIL/UNKNOWN и остальные исходные отказы не переоцениваются; их кэши не приняты к повторному использованию.

**Остаток:** принять окончательные Source/Product/runtime/private inputs; полный текущий CLI и закрытый cache handoff; 14 migration + 2 canonical controls в обоих режимах; обе неизменённые полные команды с тремя stderr-сценариями и оставшимся expected-failure control; собственное ревью, публикация в существующие PR через штатный gate и обратное чтение. Обе полные команды на Source4 пока **NOT_RUN**. Слияние не выполняется.
<!-- cache-acceptance-recovery-20261128:end -->


<!-- source5-full11-checkpoint-20261126:start -->
<a id="source5-full11-checkpoint-20261126"></a>
## Продолжение контура Serena и регрессии — 26 ноября 2026, UTC

**КТ-2 остаётся FAIL; новая попытка full11 имеет UNKNOWN внешнего CLI-контроллера.** Подготовка Source5, обновление 13 тестовых файлов, перепривязка исходных DATA и два случая фактической композиции приняты. Сборка и `go vet` прошли. Default-команда завершилась с кодом 1; tagged-команда не запускалась. Завершение исходного родителя не получено. [Полный актуальный отчёт и точные доказательства](../../docs/modernization/verification/cache-owner-custody-20261126/source5-full11/README.md).

Этот срез относится к прежнему контуру кэша/Serena/исполнителя. Общий аудит 25 ноября и его композиции `14af01e`/`c730cae`, как и все более ранние FAIL/UNKNOWN ниже, сохранены без изменения оценок. Последующие независимые результаты не подменяют историю.

**Точный источник.** Частный Test Source `001648f44bf6ef0191f1e21d92f1aecf2a2a3022`: 3508 файлов, 13 изменений только в `*_test.go`, 3495 неизменённых путей, все 2012 нетестовых файлов сохранены. Product и исторический PASS настоящей headless Serena по-прежнему принадлежат `3ebe335a2f666a5279d7fafc31a6f4dc3feedff4`. Этот PASS не квалифицирует новые production-изменения текущего #637. [Материализация](../../docs/modernization/verification/cache-owner-custody-20261126/source5-full11/source5-materialization-evidence.md) и [update2](../../docs/modernization/verification/cache-owner-custody-20261126/source5-full11/update2-source-evidence.md) закрыты отдельно; прежний Source4 checkout timeout не воспроизведён, его причина не установлена.

**Фактический полный прогон.** Build — PASS за 243,718 с, vet — PASS за 271,984 с. Default API не начал набор: подготовка 31,008 с превысила прежние 30 с, все шесть подготовительных команд закрыты. Default CLI прошёл подготовку за 24,090 с, затем внешний suite-owner превысил прежние 320 с; исходная квитанция набора не получена. Полная default-команда вернула 1 через 1332,031 с, её captures не измерены. Tagged — NOT_RUN. Внешний receipt `5acba4934a788bfbe67b36b17601ec490aaef9ea40439253e5369f8e7f264901` содержит FAIL и `finished_utc=00:40:26Z`; запись времени завершения приложения не означает выхода исходного процесса. [Разбор нового UNKNOWN](../../docs/modernization/verification/cache-owner-custody-20261126/source5-full11/full11-unknown-evidence.md).

**Уточнение контракта владения.** Ранее принятые 14 ordinary-сценариев и два случая композиции не охватывали тайм-аут внешнего named/deferred-контроллера. В этой ветке `GuardedRun.command` сохранился `subprocess.run(timeout)`, который завершает прямой дочерний процесс принудительно до передачи `TimeoutExpired`; исходный `Popen` в реестре обычных владельцев не удерживается. Получатель позднего физического завершения эту внешнюю строку не принимает. Сохранение Invocation не восстанавливает объекты внутри внешнего Go-контроллера. Отдельный будущий кандидат должен сохранить обе стороны этой границы; сроки и первоначальный FAIL не меняются. Причина длительности самого CLI-набора пока не доказана.

**Ресурсы.** Source5, full11, его кэши/временные данные, CLI scope, d11/s11 и оставленный `.syso` удерживаются; последующее наблюдение исходников, повторное измерение входов и автоматическая очистка не выполнялись. Предыдущая область UNKNOWN v7/x6d также не изменена. Отдельно подтверждены [пять переносов в trash](../../docs/modernization/verification/cache-owner-custody-20261126/source5-full11/resource-retirement-evidence.md): закрытая частичная Source4 и четыре кэша завершённых startup/provider-проверок. Идентичности сохранены, дескрипторы закрыты, доказательства и образы оставлены вне trash; удаления и очистки trash не было.

**Остаток:** исправить и адресно квалифицировать внешнюю границу владения → принять независимый согласованный источник и новую необходимую Product/Serena-квалификацию для изменённых production-входов → получить PASS обеих неизменённых полных команд → закончить ревью, синхронизацию существующих PR и учёт ресурсов. Внешнее ревью точных публичных heads остаётся REVIEW_PENDING. Новых PR, слияний, изменений установленного продукта, ручных CI и платных/квотных ревью в этом продолжении не было.

<!-- source5-full11-checkpoint-20261126:end -->


<!-- audit-remediation-20261125:start -->
## Текущее продолжение — 25.11.2026

Пользователь разрешил исправления и публикацию всех результатов в существующие PR. Слияния запрещены; новые PR не требуются. [Глубокий аудит](mcp-local-hub-audit-20261125.md) и [проверяемый реестр](mcp-local-hub-audit-registry-20261125.json) фиксируют исходный срез: 32 открытых PR, 19 замечаний, 13 заявок, 53 применённых навыка. Это исторический аудит, а не результат новых тестов.

**Опубликованы семь тематических обновлений** в #624, #629, #655, #660, #628, #671 и #659. [Публикационная квитанция](audit-publication-readback-20261125.json) сохраняет штатные native push-gate результаты и отдельное чтение точных GitHub heads: все PR открыты, Draft, не слиты. Их описания обновлены. Новое Codex-ревью именно этих heads не подтверждено, старые approvals не перенесены.

**Общая приёмка остаётся FAIL.** На составе `14af01e` build/vet прошли, полный default дал 56 пакетов PASS / 8 FAIL / 11 без тестов, tagged API/CLI — FAIL. Ошибки, timeout и закрытие исходных владельцев сохранены в [нативном разборе](integration-audit-20261125/native-evidence.md). Четыре fixture-only исправления в #664 образуют новый checkpoint `c730cae`; его адресные legacy/adopt/Sonnet/VTune проверки прошли, recovery сохраняет секундный FAIL. Контроли Fatal/Goexit подтверждают исправленную очистку. Полные наборы на этом checkpoint не повторялись.

[Воспроизводимый состав](integration-audit-20261125/README.md) даёт точный source replay всех 38 деревьев, 39 входных commits и 89 owner/path pins; это отдельный результат от Product qualification. [Матрица 19 замечаний и 13 заявок](audit-implementation-status-20261125.md) отличает исправленный код, частичную реализацию и незакрытую приёмку. Все 19 замечаний автоматически закрытыми не объявляются.

[Оптимизированный маршрут и актуальный остаток](audit-remediation-20261125.md): допущенные Product/controller fixtures и точечная диагностика → недостающие route/force-stop сценарии → один новый общий прогон → сверка заявок и точных heads. Ниже сохранены прежние контрольные точки; их FAIL/UNKNOWN не переименованы в PASS.
<!-- audit-remediation-20261125:end -->

<!-- cache-owner-custody-checkpoint-20261126:start -->
<a id="cache-owner-custody-checkpoint-20261126"></a>
## Контур Serena и полного прогона: контрольная точка 26.11.2026, МСК

**КТ-2 остаётся FAIL; итоговая приёмка не завершена.** Новый исполнитель сохраняет исходные объекты владельцев и потоков после завершения клиента. Его нативная квалификация и отдельная проверка фактической композиции прошли, однако обе обязательные полные команды завершились отказом. [Исходники исполнителя, проекции доказательств и границы проверки](../../docs/modernization/verification/cache-owner-custody-20261126/README.md) опубликованы отдельным материалом. Эта контрольная точка относится только к прежнему контуру кэша/Serena/регрессии; аудит 25.11.2026 выше и его составы `14af01e`/`c730cae` сохранены без переоценки.

**Точный состав.** Полный запуск `literal-final-v10` использовал частный Test Source `aca81a1743ccfbf3e10902769a9b071eb911919e`: 3508 файлов, ровно 11 проверенных изменений в `*_test.go` относительно `3ebe335a2f666a5279d7fafc31a6f4dc3feedff4`. Остальные 3497 файлов, включая 2012 файлов вне тестов, неизменны. Product и ранее квалифицированная Serena остаются привязаны к исходному `3ebe`; новый тестовый commit не объявляется новой квалификацией Product. Физический Source получен в отдельной области; Go overlay не применялся. Исторический UNKNOWN старой проблемной области не изменён и не превращён в допуск к её ресурсам.

**Таблица 1. Результаты в этой области.**

| Проверка | Подтверждённый результат | Граница вывода |
| --- | --- | --- |
| КТ-1. Настоящая Serena | Ранее полученный **PASS** сохранён для заявленного headless-профиля и исходного Product `3ebe`. | Без повторного запуска и без переноса на текущий #637. |
| Контракт исходного владения | **14/14 PASS** на Windows: сохранение root-owned Invocation/Thread, отказ при смерти клиента, безопасное воспроизведение PASS/FAIL, отсутствие raw output для UNKNOWN, исходный deadline и отрицательные проверки запроса. | Контролируемые сценарии; случай client-timeout использует инъекцию времени, а не измеренный 355-секундный запуск. |
| Фактическая композиция v13 | **2/2 PASS**; загружены фактические driver/adapter, до подмен проверены Source, resource grant и рабочие пути. Исходный Run регистрируется до первой команды и удерживается при ошибке финализации. | Это проверка владения и привязки путей; она не заменяет регрессию продукта. |
| Build и vet | `go build ./...` — **PASS**, 83,083 с; `go vet ./...` — **PASS**, 139,276 с. | Только частный состав `aca81a…`. |
| Default full | **FAIL**, exit 1, 1148,330 с. Подготовка API заняла 40,893 с, CLI — 48,929 с при неизменённом лимите 30 с; оба полных набора API/CLI **NOT_STARTED**. | Успешный выход inventory child не отменяет превышения общего бюджета подготовки. |
| Tagged API/CLI | **FAIL**, внешняя команда exit 1, 730,021 с; оба исходных тестовых процесса exit 2 по общему лимиту 5 минут. | В закрытых событиях API — 266 PASS / 1 SKIP, CLI — 980 PASS / 11 SKIP; эти частичные результаты не означают завершения наборов. |
| Закрытие полного запуска | Исходный parent получил exit 1 через **2295,136 с**; 19 внешних команд завершены, root issuer присоединён, сохранены 66 исходных invocations. | Независимо перечитаны 17 обычных native/I/O завершений и 2 phase/replay-привязки; отдельно приняты 4 отказавших адаптера и 6 их владельцев. Остальные 124 вложенные квитанции владельцев повторно не перечитывались. |

Обе исходные команды и их сроки сохранены:

```text
go build ./... && go vet ./... && go test -count=1 -timeout 5m ./...
go test -tags=test_state_path_env -count=1 -timeout 5m ./internal/api/ ./internal/cli/
```

**Публичные изменения тестов.** Подготовлены восемь файлов API для #665 и два файла CLI для #666: случайные фиксированные порты заменены существующим выбором доступного порта, повторные планы и проверки используют выбранный `plan.Port`. Отрицательные случаи и сроки не ослаблены. После сверки с текущей базой #664 из CLI-патча исключены два уже покрытых случая: dry-run использует normal allocator, а проверка namespace-refusal получает валидный план через существующий seam и не выделяет сокет по оставшемуся числу `9314`. В #666 остаются только три изменения для profile, cleanup и global-adopt. Публичный кандидат затрагивает **36 корневых тестов: 33 API + 3 CLI**. Восемь его конечных файлов совпадают с частным Test Source побайтно; в Windows namespace перенесены только 11 выражений порта, а в CLI adopt — два оставшихся вызова, без переноса соседних фикстур. Оба пересекающихся файла принимают узкие патчи на фактическом `62199b…` без конфликта. Изменение `TestForce_KillHappyPath_SeamMocked` уже присутствует в #666 и повторно не переносится.

Историческая частная проверка 38 корневых тестов сохранена отдельно: tagged дал **35 PASS / 3 NOT_RUN**. Для оставшихся 36 публикационных кандидатов тот же частный ledger содержит **33 PASS / 3 NOT_RUN**; это не новый запуск публичного состава. В default API/CLI эти наборы не начинались. Три не выполненных теста: `TestAdoptPlanOutputReportsOmittedSameNameClients`, `TestExecuteAdoptInstallFailureRemovesAdoptCreatedManifestAndSaysRerun`, `TestExecuteAdoptRefusesUnavailableVaultBeforeManifestWrite`. Полный PASS точных публичных heads не получен.

При восстановлении прочитаны heads #637 `123858ef8292`, #664 `62199b68b2fc`, #665 `1b6395657f1b`, #666 `e67472f606ea`; все четыре PR открыты и Draft. С предыдущего среза #637 получил отдельные production/interlock/migration изменения, а #664 — новый аудит и четыре fixture-only изменения. Они сохранены; частный ACA Source не обновлялся автоматически под новые головы. Для #665/#666 указанная в метаданных база `b884b1…` не является текущей вершиной целевой ветки #664. Саморевью и независимое внутреннее ревью узких изменений выполнены. **Внешнее ревью точных новых heads — REVIEW_PENDING**; старые одобрения и внутренние нативные проверки его не заменяют.

**Исходники опубликованы:** #665 — [`03719d32a13a20f3254eccc148684efae3c3287a`](https://github.com/applicate2628/mcp-local-hub/commit/03719d32a13a20f3254eccc148684efae3c3287a), #666 — [`50d94a7854d98b31e2c29e35e06cefedc1a2d496`](https://github.com/applicate2628/mcp-local-hub/commit/50d94a7854d98b31e2c29e35e06cefedc1a2d496). [Квитанция публикации](../../docs/modernization/verification/cache-owner-custody-20261126/source-publication-receipt.json) подтверждает обновление существующих веток без force и отдельное чтение точных байтов всех десяти файлов. PR остаются открытыми Draft; full-gate PASS и внешнее одобрение этих heads пока не получены.

**Учёт ресурсов.** Четыре закрытых и больше не используемых ресурса прежнего `literal-final-v9` — `seed-modules`, `isolated-build-cache`, `d9`, `s9` — перенесены в отдельный trash. Все четыре журнала фиксируют PREPARED → MOVED, те же исходные идентификаторы каталогов и отсутствие старого пути; `d9`/`s9` проверены как пустые. Исправление native rename предварительно подтвердило отказ на существующей цели без замены и успешный перенос с сохранением идентичности. Удалений, изменений ACL и чтения содержимого кэшей не было. Исходники, важные отчёты, журналы и прежний неудачный retirement сохранены вне trash. Перенос не затрагивал старую область UNKNOWN.

**Оставшиеся четыре этапа:**

1. По уже закрытым владельцам разделить задержки до создания ребёнка, выполнение inventory, чтение потоков и остальную подготовку; исправить доказанную причину отказа в существующем контуре, сохраняя сроки и исходные результаты.
2. Адресно квалифицировать изменённый участок и его рабочие пути; повторять пройденные проверки только при изменении соответствующих входов. Приём готового owner-контракта не требуется начинать заново без такой причины.
3. На явно допущенной композиции получить PASS обеих обязательных полных команд, включая все обязательные тесты и закрытие исходных владельцев. Проверки, не начавшиеся или прерванные timeout, остаются незавершёнными.
4. Согласовать фактические текущие ветки, сохранить новые результаты в существующих PR, получить требуемое внешнее ревью точных heads и завершить приёмку/учёт ресурсов. Слияния не выполнялись.

Повторно прочитаны и применены три профильных навыка для восстановления: Git workflow — точные preimages и отсутствие дублирования; code review — assertions, совместимость и жизненный цикл; documentation — границы доказательств и сохранение истории. Они уже использовались командой и не увеличивают прежний счётчик навыков. Новых платных ревью и запусков CI в этом восстановлении не было.
<!-- cache-owner-custody-checkpoint-20261126:end -->

<!-- startup-observation-20261126:start -->
<a id="startup-observation-20261126"></a>
### Наблюдение запуска: дополнение 26.11.2026, МСК

**Отдельный диагностический проход — PASS; полный v10 сохраняет FAIL.** На свежей копии того же закрытого default API-образа получены все 12 core-отметок и 21 Windows child-отметка, а также точный inventory 3523 тестов и одного benchmark; suite не исполнялся. Сборка наблюдаемого controller заняла 50,442 с, весь диагностический parent — 65,074 с, inventory controller — 1,703 с. Скобка вокруг `CreateProcess` и сохранения исходных handles составила 0,9668389 с; это не чистая длительность Windows API. Физическая карта ACA Source из 3508 файлов и донорский bundle неизменны; временные отметки добавлены только в controller через отдельный диагностический overlay.

Прежняя задержка owner-start → native birth около 27,9665 с **не воспроизведена**; в новом проходе сопоставимый интервал составил 0,9858517 с. Причина старого отказа и его исправление не установлены. Исходные owners/captures закрыты, окончательные result/parent имеют PASS; исходный command log остаётся RUNNING как журнал двух завершённых команд и не переписывается. Это наблюдение не является квалификацией performance-кандидата, повторением Serena или PASS обязательной регрессии. [Подробное наблюдение и границы измерения](../../docs/modernization/verification/cache-owner-custody-20261126/startup-observation-20261126.md), [производная проекция с SHA и всеми отметками](../../docs/modernization/verification/cache-owner-custody-20261126/startup-observation-20261126.json). Четыре оставшихся этапа и REVIEW_PENDING внешнего ревью сохраняются.
<!-- startup-observation-20261126:end -->

<!-- provider-helper-qualification-20261126:start -->
<a id="provider-helper-qualification-20261126"></a>
### Квалификация provider helper: дополнение 26.11.2026, МСК

**Адресная квалификация двух тестовых изменений — PASS: 3/3 provider-теста, 0 SKIP.** Проверены образы helper, принадлежащие активному корню `TestMain` и переиспользуемые по архитектуре; существующие вызовы создания, ожидания и очистки отдельных child сохранены. Состав — частный ACA Source с двумя точными test-only overlay replacements, без изменения физических 3508 файлов и без новой квалификации Product/Serena. Сборка тестового API-образа заняла 155,445 с, три сценария — 56,810 с, вся операция — 222,105 с. Все пять native-команд завершились с exit 0; получены исходный tree closure, EOF/закрытие потоков и присоединение 11 I/O workers. Source, входы, образы и идентичности свежих cache неизменны.

Четыре отдельных child и две сборки архитектур 386/AMD64 следуют из проверенного кода и трёх PASS; отдельного журнала их PID/образов нет. Ускорение относительно сопоставимого запуска не измерялось, прежний отказ 30-секундной подготовки этим проходом не воспроизводился. **Полный v10 остаётся FAIL**, mandatory argv/сроки и REVIEW_PENDING внешнего ревью сохранены. [Описание квалификации и границ вывода](../../docs/modernization/verification/cache-owner-custody-20261126/provider-helper-qualification-20261126.md), [производная проекция с exact pins и ledger](../../docs/modernization/verification/cache-owner-custody-20261126/provider-helper-qualification-20261126.json). Следующий этап — приём фактической новой source/runtime композиции и обе обязательные полные команды.

Двухфайловое изменение опубликовано в #665 на [`d30326c099ced46984cee38d4455498d3209a967`](https://github.com/applicate2628/mcp-local-hub/commit/d30326c099ced46984cee38d4455498d3209a967); независимое Git-чтение подтвердило оба after-image. Полная регрессия этого публичного head не выполнялась; адресный PASS частной композиции на него не переносится.
<!-- provider-helper-qualification-20261126:end -->



<!-- cache-validation-checkpoint-20261124:start -->
<a id="cache-validation-checkpoint-20261124"></a>
<!-- source-v4-closed-failure-20261126:start -->
### Закрытый отказ подготовки Source-v4: дополнение 26.11.2026, МСК

Новая физическая копия ещё не допущена: первая подготовка Source-v4 завершилась **закрытым FAIL** на третьей из 14 команд Git. `checkout-c3` превысил рабочий срок 120 с; полный интервал этой команды 120,0317697 с, возврат запуска — 0,0128235 с от её начала. Все три исходных процесса и шесть потоков чтения закрыты; новая неопределённость владения не возникла. Точный Product-коммит и полная карта Source-v4 не выданы. Применение 13 тестовых изменений и новый полный `literal-final-v11` — **NOT_RUN**; прежний full-v10 остаётся FAIL.

[Описание отказа и границ допуска](../../docs/modernization/verification/cache-owner-custody-20261126/source-v4-closed-failure-20261126.md) и [проекция исходных контрольных файлов](../../docs/modernization/verification/cache-owner-custody-20261126/source-v4-closed-failure-20261126.json) сохраняют actual parent `3763922b…` и original receipt `d8eadddd…`. Причина длительности внутри Git пока не установлена. Следующая подготовка использует отдельный Source-v5 и трассировку этапов Git в принадлежащий исполнителю stderr; прежние сроки команд и обеих полных проверок сохраняются. Исторический UNKNOWN удержанной области и REVIEW_PENDING внешнего ревью не пересмотрены.
<!-- source-v4-closed-failure-20261126:end -->

## Проверка кэша: действующая локальная контрольная точка, 24.11.2026

**Область:** частная Windows-композиция `3ebe335a2f666a5279d7fafc31a6f4dc3feedff4` (3508 исходных файлов), не master и не проверка точных публичных голов. Этот подраздел уточняет только контур Serena/регрессии/интеграции и не заменяет общий остаток A–D.

| Контрольная точка | Фактический результат | Остаток |
| --- | --- | --- |
| КТ-1. Serena | **PASS в заявленном headless-профиле:** настоящая установка, квалификация, Ready, реальный потребитель MCP (Model Context Protocol), исходные владельцы и потоки закрыты; 63,70 с. Обе частные сборки приняты, в том числе `test_state_path_env` с 21 командой, 44 файлами вывода и 5509 уникальными проверенными входами. | Не распространять этот результат на конфигурацию GUI по умолчанию, другие Source или публичные головы. |
| КТ-2. Регрессия | **FAIL.** `go build ./...` и `go vet ./...` вернули 0; пакеты `cmd/mcphub` и `cmd/mcphub-launcher` прошли. Обычный `go test` вернул 1 после 260,616 с; полный запуск 436,185 с. Исполнитель `internal/api` остановился до выполнения тестов на `incoming-product`: native exit 0, active_zero и handles_closed=true, но original_readers_joined=false и cleanup_deadline_exceeded=true. Остальные пакеты не приняты; tagged-команда не запущена. | Разрешить именно исходную неопределённость владения, сохранив FAIL и unsafe-stop; подтвердить безопасное завершение или явно удержать старую область. Исправить причину задержки; на допущенных исходниках провести обе исходные команды с неизменёнными сроками, проверкой всех исходных владельцев и составом тестов. |
| КТ-3. Интеграция | Частично: #637/#664/#665/#666 остаются открытыми черновиками. Результат частной композиции не присваивается их текущим вершинам. | Проверить точные текущие ветки, обновить собственное ревью, доказательства, единый отчёт и disposition исторических ресурсов; слияния не выполнять. |

**Контракт диагностики.** В `guarded_run_commands_hidden_tool_console_v1.py` завершение `drain` и возврат `Thread.join` являются различными фактами. В `literal_go_exec_adapter_ready_v1.py` исходный UNKNOWN сохраняет отказ, но завершение адаптера не сохраняет исходные daemon-потоки для последующего подтверждения join. Это недостаток диагностической восстанавливаемости, а не доказанная причина задержки. Отдельный локальный кандидат добавляет наблюдения имени, native_id, времени и состояния каждого join, не меняя срок, условия quiescence или допуск; он не активирован в полном запуске. На Windows Python 3.15.2 отрицательный контроль прежнего диагностического кода не получил детализированного наблюдения; четыре контролируемых случая кандидата прошли (завершённый, удержанный после EOF/close, незапущенный, исключение join). Это синтетическая проверка, не повторение остановленного нативного сценария.

**Две обязательные команды неизменны:**

```text
go build ./... && go vet ./... && go test -count=1 -timeout 5m ./...
go test -tags=test_state_path_env -count=1 -timeout 5m ./internal/api/ ./internal/cli/
```

**Идентичности локальных доказательств (SHA-256):**

| Артефакт (относительно рабочей области проверки кэша) | SHA-256 |
| --- | --- |
| `runs/native-consumer-headless-v10/root-receiving.json` | `3354db3bcc94d58cb8db3e5450107fac8234a76af685d646a3a455ff7bdd8d65` |
| `runs/serena-state-final-v7/root-receiving.json` | `d9028965d82599de2b87c0d46d6dcb984f98a481cafa1cfcdbdb7d853951d21d` |
| `literal-final-v7-launch.json` | `f22aa31121eee2f078317752df2b906fceb7d1165b78ea930c2d1d4a8df4faf3` |
| `runs/literal-final-v7/receipt.json` | `41bbc26ed49ef9b7923b3c3cd2eefdf84b1f409ae0ae8d4035ec8a4bc27d5131` |
| `runs/x6d9108ff9d42/receipt.json` | `56ac98783e2765c03afa346c66e396e8afa8f3ef94bf0413523361e507197482` |
| `runs/literal-final-v7/unsafe-stop.json` | `6f7ef2719d5e1cf2b0d5c0fe128a14284d9575bb4860a5995eb556db51a61678` |
| `qualify_worker_join_diagnostics_v1.py` | `3147c1a83f4c465622a72b10622d4042f142f5df2ac0207e77812d83dd266417` |
| `worker-join-diagnostic-v1/guard-candidate.py` | `2656c60a1223f38ee3afa9fb7cf7ff517310b6f5d1014c660092ab427a4ea81b` |
| `worker-join-diagnostic-v1/candidate.patch` | `c99f4c5e9a0ba175b06fef8ecd767c0c8e276d2e39c50e881a784eb4cb93158d` |
| `worker-join-diagnostic-v1/receipt.json` | `0e5672b310f500a747ca19a48f33af5f7c6b3ac3e4bfd5b8b7d20ce27b67e5ed` |

Хеши управляющих записей прочитаны повторно. Неизмеренный вывод отказавшей команды, удержанный файл `internal/api/zz_qualified_api_versioninfo_windows_amd64.syso`, связанные исходники/кэши и область запуска сохранены. Новый запуск исходного gate и автоматическая очистка не разрешены до решения UNKNOWN; отсутствие процесса при более позднем наблюдении не заменяет исходный join. Кандидат и его испытание сохранены вне trash. Результаты прежних попыток не переписаны.

Публичные кодовые головы перед этой документационной публикацией: [#637](https://github.com/applicate2628/mcp-local-hub/commit/8fd3c20592655c03461676d95c41ba2993e81b61), [#664](https://github.com/applicate2628/mcp-local-hub/commit/c4bd4a0ff5a72b780bd00b44fbb25623b0db4dfd), [#665](https://github.com/applicate2628/mcp-local-hub/commit/1b6395657f1b88d3fe7de3a792473abdeb82b29d), [#666](https://github.com/applicate2628/mcp-local-hub/commit/e67472f606eac43efaf9aa0aab28d1994e73a7b2). На этих точных головах два полных gate не приняты. В этом инкременте — никаких новых PR, слияний, изменений установленного продукта, установок или ручного CI.

### Продолжение 24.11.2026: обработка ошибки join и нативная квалификация

**Дефект подтверждён:** исходный `_ordinary_command` и первый диагностический кандидат прерывают обход потоков, если первый `Thread.join()` выбрасывает исключение, оставляя команду в промежуточном `running`. Отрицательные контроли обоих точных вариантов воспроизвели это на реальных каналах Windows с моделируемым владельцем процесса и инъекцией исключения join.

Новый отдельный кандидат сохраняет исходные объекты и исключения, проверяет оставшихся работников в прежнем едином сроке завершения, учитывает отказавший join в признаках присоединения, публикует UNKNOWN до повторной передачи исходного исключения. Измерение захватов и следующая команда запрещены. Добавлено время завершения тела работника для различения его выхода и ожидания Thread.join. Изменения вне этого участка отсутствуют (обратное преобразование даёт точные исходные байты предыдущего кандидата). Сроки, критерии успешности и нативный владелец не ослаблены. Исходный установленный модуль не изменялся.

**Квалификация:** 2 отрицательных контроля; 5 из 5 сценариев полного метода на реальных каналах с моделируемым владельцем (ошибка stdout, stderr, stdin и два нормальных режима). Первоначальный отдельный нативный этап не начался, поскольку Commander не имел присоединённой скрытой консоли: исходный отказ сохранён. В новой изолированной области создан штатный скрытый сеанс, исходный контроль консоли сохранён. **12 из 12** настоящих дочерних процессов Python 3.15.2 через исходный установленный Windows Job owner прошли; 6 файловых входов по 65536 байт, выходы обоих каналов по 3 или 65536 байт, 30 исходных потоков. Все 12 имеют direct_reaped, active_zero, handles_closed, отсутствие native issues, подтверждённые join, измеренные захваты и сроки в пределах исходных. Максимум времени одной команды 0,095957 с; максимум вызова join 9,3 мкс; общий родительский приём 0,807348 с, код выхода 0. Это квалификация кандидата исполнительного механизма, а не запуск Go-тестов или повтор отказавшего incoming-product.

| Новое локальное доказательство (относительно той же D-области) | SHA-256 |
| --- | --- |
| `qualify_worker_join_failclosed_v1.py` | `aef1b0fd0f73f694ba79b6be0c59284daa15cbe1c1a03af2f6ce6a0b4b806e89` |
| `worker-join-failclosed-v1/guard-candidate.py` | `4829608cff447c5299d543ff30a20530961ce8fd9ad43c901e3c8306cad822bb` |
| `worker-join-failclosed-v1/candidate.patch` | `d9d119d518df8b091159f6941b4d710124031e4a73955ae78bff0ec7c5d240ea` |
| `worker-join-failclosed-v1/receipt.json` (PARTIAL: нативный этап не начинался) | `f43e86f99d54ffcc622db199ff48c3c9fb703b6bfbfbd18f73288e75f3c9367b` |
| `qualify_worker_join_native_v1.py` | `81966f955a06deadb228ef8508c42cd40930c41ee09b8a9187741ac01bcdbec1` |
| `worker-join-native-v1/receipt.json` | `20b7355f9194369ebbe18f1515335a56b03cfe89ee1aa01dfe80cc84710345ff` |
| `worker-join-native-v1/root-receiving.json` | `379aeb36d9998fbc2273f645f82a8e0579671c3dde8a3d8b886d03b8736f301d` |

**Ограничение и остаток:** исходная задержка 10 с не воспроизведена, причина её не доказана. Новая обработка исключения исправляет отдельный подтверждённый дефект, не выдаёт поздний выход за прежний join и не восстанавливает уничтоженные оригинальные объекты старого адаптера. Проверить будущий контракт сохранения живой исходной опеки при UNKNOWN без изменения исходного результата или бюджета; решить допустимый отдельный приём нового Source/прогона без доступа к удержанной старой области. Три контрольные записи прежнего FAIL и unsafe-stop повторно сверены, хеши совпали. Захваты, исходники и кэши остановленного прогона не читались и не перемещались. Кандидат не активирован в полном gate; оба обязательных gate и КТ-2/КТ-3 остаются открытыми. Никаких новых PR, слияний, установок или ручного CI.

<!-- cache-validation-checkpoint-20261124:end -->

**Актуальное продолжение, 22 ноября 2026 года, МСК.** В #660 опубликован
`203c7bacef98c0445549512a2b6cab61eca6dcd1`: две upgrade-ветви сохраняют
первоначальную и восстановительную ошибки и снимок, weekly-refresh использует
восстановление только при свободном имени и сохраняет неподтверждённую текущую
задачу. Все 15 файлов, единственный родитель и дерево прочитаны обратно.
В #663 уже имеется `65fea0b567a80f8793ccd417e9503c674e340f72` с зависимостью
`GUIOwnerLifecycle`, переданной из реального приобретения GUI-блокировки;
это изменение дополнительно проверено чтением, повторно не создавалось.

Для Serena/Product сохранены **37 основных и 74 расширенных входа** на точном
master, manifest и воспроизводящий скрипт. Все 111 сохранённых вариантов
сверены; ожидаемое полное дерево из 3309 файлов вычислено независимо.
Коммит этого полного Source, source epoch, издатель и Product **не выпущены**.

Адресные проверки Scheduler прошли на перечисленной композиции, включая
`test_state_path_env`; отрицательные контроли и все сырые события сохранены.
**Weekly lock-order gate остаётся FAIL** на неразрешённых вызовах локального
cleanup существующего защищённого writer. Общий архитектурный барьер #663
также **FAILED: New=387 / Stale=128 / Grown=42**, workers=72 внутри New.
Полные Go-наборы, нативные/установочные сценарии и внешнее ревью новых голов
остаются открытыми. Свежая очередь: **30 открытых Draft PR**; фактический
master — `75dbc6406123e22468f168b861d5e0622c9d5769`.

[Текущий остаточный план A–D](#p0-next-residual-20261122) ·
[Scheduler: результаты и пределы](https://github.com/applicate2628/mcp-local-hub/blob/203c7bacef98c0445549512a2b6cab61eca6dcd1/docs/modernization/verification/scheduler-upgrade-recovery-20261122/README.md) ·
[Serena/Product: точная композиция](../../docs/modernization/verification/serena-product-composition-20261122/README.md) ·
[Квитанция публикаций и уборки](residual-closeout-20261122.json).
Новых PR, закрытий, слияний, force push и удаления ветвей в этом проходе нет.
Прежняя вводная контрольная точка сохранена в
[19732eb7](https://github.com/applicate2628/mcp-local-hub/blob/19732eb7f58d1381a5cd042975a3ecfd32256669/.plans/2026-11/open-pr-integration-20261117.md).
Следующие записи описывают историю со своими точными источниками и пределами.

**Предыдущая контрольная точка P0, 22 ноября 2026 года, МСК.** Результаты опубликованы у прежних владельцев: #663 — общий объект API для восьми manifest-операций и удаление семи исчезнувших исключений (`d39b99db427eee026af12f8120c24477a2d9612a`); #660 — передача ошибок остановки в четыре операции жизненного цикла (`b575b2c1c44c03bd14da281f8b81f50c6aec4bb9`); #657 — точный относительный состав Product (`477f6e3f66eca482e2267351af3535c62db8ebb2`) и совместимость разбора исходника с заявленным PowerShell 5.1 (`f20bc4ae5a369e7c0be0f7ad4a0f0ba9ea758a57`). Код и доказательства прочитаны обратно. Новых PR, слияний, принудительной перезаписи и удаления ветвей нет.

Архитектурный барьер остаётся **FAILED**: `New=388`, `Stale=128`, `Grown=42`; 72 workers входят в New. Адресные GUI и Scheduler проверки, сборки и `go vet` прошли на закреплённых исходниках; Product проверен отдельно по составу путей и нативному разбору скрипта. Это не выпуск нового Product и не общая продуктовая приёмка. Полные default/tagged Go-наборы — **NOT_RUN**, внешнее ревью новых голов — **PENDING**.

Порядок оставшейся работы закреплён четырьмя этапами **A → B → C → D** в §3. Свежая адресная сверка семи ключевых PR не выявила полностью поглощённого владельца; соответствующие ветки остаются самостоятельными. [Сверка областей ответственности](continuation-scope-audit-20261122.md), [публикации, исходники и квитанции уборки](p0-continuation-closeout-20261122.json), новые результаты — в §6. Прежние завершённые результаты ниже сохраняют свои исходные границы.

**Второй адресный инкремент 22 ноября 2026 года: Go reader и Relay опубликованы.** В новом самостоятельном #668 исправлены завершение чтения, ошибки close и строгое отсутствие у действующего Go-владельца (`1b7655ae9a0dec7d6821d8419087fd92ccadbb62`); в существующем #629 согласованы версия MCP, принятие сессии после полного вывода и серверный интервал повторного GET (`4b6ec39930cb5a0498dba068b99dbf29ba7129b7`). Подтверждён readback 13 и 11 публикационных файлов соответственно. Оба коммита имеют одного родителя; #668 независим от Rust #627 и Serena #643. Точные составы и пределы — [Reader][go-reader-close], [Relay][relay-session-retry] и новая контрольная точка §6.

Свежая очередь после этого инкремента — **30 PR, все Draft**; master остаётся `75dbc6406123e22468f168b861d5e0622c9d5769`. Доноры в этом инкременте не закрывались; слияний, force push и удаления веток не было. Полные стандартные и tagged Go-наборы — **NOT_RUN**, внешнее ревью точных опубликованных голов — **PENDING**. Собственная Windows-копия перенесена в trash после публикации и сверки: 7 042 файла, 483 каталога, 136 416 620 байт и полный инвентарь совпали; исходный путь отсутствует. После обратного чтения плана шесть локальных рабочих каталогов также перенесены в trash: 7 224 файла, 288 каталогов с шестью корнями и 234 260 451 байт совпали; исходные пути отсутствуют. Обязательные результаты и восстановление сохранены вне trash. [Квитанция Reader/Relay](reader-relay-closeout-20261122.json).

**Историческое первое продолжение 22 ноября 2026 года: три адресных результата опубликованы.** В #667 ограничены время ожидания и удерживаемый вывод version-команд (`1eb934595d3c21954d0bddb934be57a3fe3138cf`); в #629 ограничены конечные HTTP-тела и данные одного SSE-события, сохранены ошибки и однострочная доставка без повторения POST при redirect (`f11cd6cf1f4031f3a2d7db60fb5d4edf19d0a4da`); в #660 сохранена квалификация композиции с `BackendRunHold` текущего master (`0bdb725ed261c532eba07d645c2a14880d12b9fd`, документы и архивные тестовые подмены). Все опубликованные файлы прочитаны обратно и совпали побайтно. Собственное и дополнительные внутренние ревью выполнены; внешнее ревью точных голов, полные Go-наборы и нативные/продуктовые критерии остаются открытыми. Краткие результаты — новая контрольная точка §6; [квитанция публикации и переноса](continuation-closeout-20261122.json).

При исторической сверке после этих первых публикаций открыты **29 PR, все Draft**. Новых PR, закрытий, слияний, force push или удаления веток в этом продолжении не было; master остался `75dbc6406123e22468f168b861d5e0622c9d5769`. Прежние количества ниже относятся к своим историческим датам.

**Контрольная точка P0, 21–22 ноября 2026 года (МСК).** Полезные 28 файлов #658 сохранены на master `75dbc6406123e22468f168b861d5e0622c9d5769` в checkpoint `858812988833a84368c60fba1540ae601155fa71`. Ранний daemon dispatch исправлен и проверен; адресные API/CLI helper и stdout-фикстура подготовлены отдельными владельцами. Архитектурное продолжение опубликовано в [#663](https://github.com/applicate2628/mcp-local-hub/pull/663). [Новый отчёт P0](../../docs/modernization/verification/p0-safe-test-gates-2026-11-21/README.md) содержит точные источники, выполненные проверки и открытые условия full Go. Опубликованы #664 (компактная замена #658), #665 (API), #666 (CLI) и #667 (stdout-фикстура). После обратного чтения #658 закрыт **22.11.2026, 00:20:44 МСК**, `merged=false`; исходная ветка сохранена. В этот момент открыты **31 Draft PR**. Точные refs, readback и снимок очереди: [квитанция закрытия](p0-publication-closeout-20261122.json), [проверка публикаций](p0-publication-readback-20261122.json).

**Продолжение Serena, 22.11.2026, 00:46 МСК.** В существующем #643 опубликована согласованная композиция исходного generation owner, build-constraint pin и cleanup deadline: `daaa04c14bc3944babd4efbc3a125eaf495e6534`. Сохранены все полезные дельты #648/#652; полные деревья, 25 Go-файлов и отчёт прочитаны обратно. После этого #648/#652 закрыты без слияния, обе исходные ветки сохранены. Открыты **29 Draft PR**. [Отчёт Serena](https://github.com/applicate2628/mcp-local-hub/blob/daaa04c14bc3944babd4efbc3a125eaf495e6534/docs/modernization/verification/serena-owner-composition-2026-11-22/README.md), [readback](https://github.com/applicate2628/mcp-local-hub/blob/daaa04c14bc3944babd4efbc3a125eaf495e6534/docs/modernization/verification/serena-owner-composition-2026-11-22/publication-readback.json), [закрытие и очередь](serena-composition-closeout-20261122.json).

**Продолжение CMake, 22.11.2026.** В существующем #624 опубликована защита отмены после последнего чтения: `5ee707f388dbcdd448d910ab7c2c65b4cdad0424`. Новый код и восемь случаев регрессии квалифицированы на master75 с пятью точными overlays: 19 тестовых/подтестовых PASS + PASS пакета; прежний код сохраняет Go exit1, 4 PASS и 6 FAIL. Форматирование, обе race-компиляции и build/vet затронутого пакета прошли. Readback девяти текстовых файлов, 21 Go-файла пакета и Git blob архива завершён. [Отчёт][cmake-terminal] и [квитанция](cmake-terminal-closeout-20261122.json). Реальный consumer profile, память/параллельность/задержки и полный Go остаются открытыми.

**Исторический аудит после #662, 21 ноября 2026 года.** Текущий `master=75dbc6406123e22468f168b861d5e0622c9d5769` (0.4.65): #662 включён до этого аудита, 37 коммитов от прежнего `a7d92d28`, 219 изменённых файлов. Открыты **27 Draft PR**. Проверены все **114 веток**, метаданные **658 PR**, кодовые владельцы/контракты открытой очереди и текущие отзывы. **Ни один открытый PR не доказан полностью поглощённым master.** Полная карта, точные вершины, реальные механизмы и ограничения: [аудит после #662][audit-current].

R24/R25 остаются завершёнными в опубликованной области. [Комплект R25][r25] содержит 70 файлов; проверка опубликованных байтов и прежние нативные результаты сохраняют собственные источники и даты. В данном аудите новые продуктовые проверки не выполнялись. Документационные исправления #627/#631 не расширяют квалификацию исходного кода.

**Продолжение после аудита:** в #660 опубликована адресная защита восстановления устаревших задач, `1cffaab021686a7ae27a5ffc038f280160f96a60`. Новые проверки и оставшиеся условия приведены отдельно в контрольной точке §6 и [отчёте][prune-recovery]; исторические результаты ниже не переносятся на новую голову.

Вся прежняя история сохранена в [этом же файле на неизменяемом `cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6`][history]. Якоря §8 ведут к историческим разделам; их квитанции относятся только к исходным источникам/входам.

## Оглавление

[Последние результаты P0](#p0-next-results-20261122) · [актуальный остаток A–D](#p0-next-residual-20261122).

1. [Цель, источники и ограничения](#1-цель-источники-и-ограничения)
2. [Результат аудита и ответственность PR](#2-результат-аудита)
3. [Порядок выполнения и внешние входы](#3-порядок-выполнения)
4. [Обязательные критерии приёмки и прежние результаты](#4-обязательные-критерии-приёмки)
5. [Что сознательно исключено](#5-что-сознательно-исключено)
6. [Отчёт по каждому шагу и опубликованным продолжениям](#6-отчёт-по-каждому-шагу)
7. [Ссылки и обозначения](#7-ссылки-и-обозначения)
8. [Индекс сохранённой истории](#8-адресная-диагностика-тайм-аутов-и-зависимостей-17112026)

## 1. Цель, источники и ограничения

Повышать корректность и простоту существующих PR, сохраняя уникальные правки, тесты и доказательства. **Слияние PR в любые ветки, включая auto-merge/squash, агенту запрещено.** Уменьшение очереди допустимо только после доказанного поглощения.

R24 разрешает компактные переносы в существующие целевые PR: один родитель — точная целевая вершина, без переписывания истории и посторонних изменений master. Это заменяет прежний запрет переносов. Публикация и закрытие поглощённых доноров входят в задачу; ветки не удалять.

Не разрешены новые установки/зависимости, платные/квотные исполнители, ручной CI, изменение установленного продукта, политики и полномочий Windows, сообщения и отзывы без отдельного допуска. Удалённая работа — только `wave-work`. Подтверждённо ненужное переносить в trash; активное, единственные копии и восстановление сохранять вне него; trash не очищать.

Основания: [правила][rules], [порядок приёмки][runbook], точные головы/деревья/полные различия, исходные квитанции и [R22/R23][r22]. Старые проверки не повторять ради даты; результат прежнего источника не переносить на новый HEAD.

## 2. Результат аудита

**Таблица 1 — существующие владельцы и фактические зависимости.** Подробный исходный срез 27 PR на 21 ноября — в [аудите][audit-current]; последующие адресные изменения отражены ниже и в §6. Повторная сверка 22 ноября подтвердила 30 открытых PR, все Draft; адресная проверка самостоятельности семи владельцев сохранена в [дополнении](continuation-scope-audit-20261122.md). Сохранение полезного изменения не означает готовности.

| PR / область | Подтверждённое состояние и ответственность |
|---|---|
| #623 / #664 (прежний #658 закрыт) | #623 хранит доказательства и историческую доску Rust; #664 — действующий порядок работ, канонизация инструкций и изоляция тестов. #658 закрыт после сохранения полезных изменений; исходная ветка оставлена. `AGENTS.md` ещё не принят в master. |
| #632 → #635 → #637 | Выданный PATH → source-issued publisher → исходное приватное пространство и миграционные фикстуры. Две parent-проверки перенесены в потомков; текущие parent heads не стали их предками. Все 14 файлов закрытого #636 сохранены в #637. |
| #643 ← закрытые #648/#652 | Три обязанности согласованы у существующего владельца #643: исходное дерево и cleanup deadline, build-constraint pin и чтение через исходный generation owner. `installPreparedSerena` получает оба полномочия явно. 18 публикационных путей, семь сохранённых путей #643; полный source subtraction и readback выполнены. Доноры закрыты после сохранения, ветки оставлены. Сквозная установка и продуктовые критерии остаются открытыми. |
| #646 / #647 / #649 | Предпочтение Python; среда сборки Windows; SERENA_HOME/USERPROFILE qualification host. Это разные стадии. Полезный остаток #639 уже включён в #647. |
| #650 / #653 / #654 / #655 | Endpoint/request/close; TCP-наблюдение; точный readback bound Ready; finalizer до отмены. В текущем master подтверждены ещё не исправленные несогласования, которые устраняют #650/#654/#655. #656 уже поглощён #650. |
| #657 | Отдельная нативная Product-фикстура. Inventory в `build.ps1` уже согласован с master, а разбор исправлен для PowerShell 5.1; [результаты][product-inventory] и [parser][product-parser] закреплены отдельно. Нужен нативный Product согласованного актуального источника; прежняя версия 0.4.60 и проверенный builder версии 0.4.65 не являются новым выпуском. Обычная сборка остаётся schema 3/identity-v1; V2/V4 код требует отдельного compiled-registry входа. |
| #660 | Планировщик и install/adopt recovery. Адресный инкремент `1cffaab021686a7ae27a5ffc038f280160f96a60` исправляет `pruneObsoleteServerTasks` у существующего владельца: снимок на диске до удаления, остановка после ошибки `Delete` при неподтверждённом прежнем определении, восстановление только при свободном имени и передача ошибки неполного восстановления. Проверенная композиция и результаты — [свидетельства][prune-recovery], контрольная точка §6. Адресная композиция с master и сохранением BackendRunHold квалифицирована в [новом отчёте][scheduler-hold]; опубликованы документы и неактивные тестовые подмены. Нативная/полная приёмка и внешнее ревью остаются открытыми; PR остаётся Draft. |
| #628 / #659 | Наблюдение PID/image/start/RSS и tri-state port для управления — разные контракты. У каждого один изменяющий код владелец; пакет измерений получает закреплённые результаты, не правит их параллельно. |
| #624 / #626 / #629 | CMake/public JSON; Relay-нагрузка; исходный stdin и ошибки stdout. В #629 сохранены пределы конечного HTTP-тела и данных SSE-события, причины ошибок и однострочная доставка без POST redirect replay ([прежний отчёт][relay-response]). Новый инкремент согласует MCP-Protocol-Version, принятие сессии после полного вывода и серверный retry; один настоящий GET-SSE/reconnect сценарий доставил 32/32 сообщения ([новый отчёт][relay-session-retry]). Память и нагрузочный профиль #626 остаются открытыми. Возобновление SSE-ответа, начатого POST, не реализовано; прежний GET→405 из #626 не проверял возобновление потока. |
| #625 → #644 → #631 | Rust owner → ProcessView/SID → Go/C/Rust FFI. Реального продуктового consumer нет; Go уже имеет свой исходный process/Product owner. Дрейф parent README не является ABI-несовместимостью. #631 README/header уточнены; #644 сохраняет только документальный EOF-конфликт. |
| #627 | Самостоятельный Rust reader. Ссылка evidence исправлена без изменения кода/тестов; 16/16 относится к точному кандидату и его байтам. Собственные stat/close/combined failures и реальный адаптер Go остаются открытыми. Адресное исправление уже действующего Go reader опубликовано отдельно в #668 и не переносит свой PASS на Rust. |
| #668 | Действующий Go reader: передача владения до close, сохранение первичной и close-причин, очистка результата и чистое отсутствие у двух непосредственных потребителей. Отдельный владелец от Rust #627 и Serena #643. Windows-квалификация и Linux compile-only сохранены в [отчёте][go-reader-close]; Linux/amd64 runtime принят отдельно: 5 корней/15 подтестов на head #668 и 3 корня/7 подтестов на Source52 в каждом режиме. Полные наборы, остальные платформы, реальные OS metadata/close отказы и внешнее ревью остаются открытыми. |
| #661 | Самостоятельный предметный критерий ошибки в существующей таблице 34 случаев. Не дублирует #658, производственный код не меняет. |

В исходном аудите автор всех 27 PR — `applicate2628`; GitHub assignees/requested reviewers отсутствовали. `CODEOWNERS` в master нет. Таблица назначает **технические компоненты**, а не людей или полномочия на системные действия. На master `75dbc640…` исходный аудит обнаружил отсутствие правил долга для mcproute/binaryadmission и 96 baseline-ссылок на девять исчезнувших GUI-путей. В опубликованном #663 правила и перенос этих записей уже сохранены; это различие master и ветки, а не новая невыполненная задача. Пустой workers.yaml допускает legacy workers через baseline и не доказывает отсутствие работ.

После #662 маршруты Serena/LSP принадлежат `internal/mcproute`. Отдельный route не владеет GUI aggregate/idle/prune/autoregister: он сообщает `RouteAggregateNotOwner`. Автоматический `PruneWorkspace` сохраняет регистрацию/intent. Новая project-enrollment композиция имеет только тестовые вызовы; ограничения общих token/group путей уже действуют. Эти различия подтверждены по producer и consumer, не по названию файла.

Все 31 исходное имя ветки и пять доноров R24 сохранены. Из 114 вершин 20 являются предками master (включая master), 94 разошлись; это не основание массово удалять или объединять ветки. Три ветки без найденного PR сохранены в полном реестре. Общие файлы не доказывают одинаковой ответственности.

## 3. Порядок выполнения

<a id="functional-route-20261126"></a>
**Действующий маршрут на 28 ноября 2026 года: 1 → 2 → 3 → 4 → 6.** Сначала получить работающие пользовательские сценарии с обязательной сохранностью данных и исходных владельцев. Оставшееся усиление контрактов A и измерения/эксперименты C находятся в блоке 5. Это изменение порядка, не закрытие A–D: невыполненные обязательные критерии остаются открытыми. Единственный общий маршрут принадлежит #664; [аудит 25 ноября](audit-remediation-20261125.md) и отчёты владельцев сохраняют собственные причины, условия и свидетельства.

**Точный текущий срез.** Срез A–D сохранён поверх опубликованной вершины #664 `5a15e4f4bbf64442677e3443054a1bdb277505bd`. Включённые параллельно изменения #628 сохранены; новая композиция кода не наследует PASS Source52. Исторические Source727/Source74e и более поздний Source59f сохраняют отдельные результаты; сведения Source59f ниже относятся к описанию #664 от 28 ноября, 19:28:45 МСК, а не к новой приёмке их сырых captures. Текстовые капсулы сохраняют точную композицию Source52 `52a2d9ef57b7c372b9fa149adf062ad7e503b22d`, tree `51258ebd9ad3a654418b6ecb9163947734ef0314`, и выбранные изменения #660 + #669. Отдельно принят ProductSource `b8d44b8cdfa2f57d17d80a2a59f3f7b6a6ec4647`, tree `20073292f09ba34bb225ae1cda82da0eba0782de`, единственный parent Source52; это не полная функциональная квалификация. Полные main5e и physical2b восстановлены. Ближайший блокер B — полный receiver либо точная пара preimage + patch, template9315 и canonical manifest с привязкой 12 полученных Go-файлов, включая восстановленный owner с `TestOnlyLateGate`. Старый опубликованный owner несовместим с восстановленными current cases/main/gate; подстановка его по совпадению имени запрещена. [Проверка восстановления и POSIX от 28 ноября](../../docs/modernization/verification/failed-owner-receiving-20261126/recovery-20261128.md). Прежняя цепочка P02 → v1 → v2 → v3 и её результаты ниже сохраняются как история; повторять replay не требуется.

**Новое наблюдение A, 28 ноября, 16:13:48 МСК.** Установленное `\mcp-local-hub-liveness` прочитано дважды через Windows Task Scheduler: `StartBoundary=2026-06-10T00:00:00`, эффективные Calendar/Logon/Settings `Enabled=true`, Registered Enabled=true, State=3 (Ready), interval=PT1M, days=1. XML и Registered Enabled совпали в двух чтениях; три COM-объекта освобождены, исходные процессы/читатели CLOSED. Наблюдатель не изменял задание. Это приёмка getter-наблюдения, а не полного matcher/Create/export/Ensure, logon, Product identity или установленного lifecycle. [Точный отчёт #660](https://github.com/applicate2628/mcp-local-hub/blob/8204d3400cbfde401850d3acd3479fb8b1450fd3/docs/qualification/install-scheduler-generation-20261123/installed-liveness-20261128/README.md).

**Дополнительный поиск B.** Перечислены 68298 доступных Git objects (33451 blob) из трёх существующих stores; прочитаны 5985 уникальных blobs, 203394778 байт. Проверены 312 декодированных транспортных объектов, 266 архивных путей/58 SHA-256 и 13636 кандидатных записей. Точных целей и префикса 9315 не найдено. Область ограничена; неполная Git-история, архивные ошибки/пропуски и ранний launcher с terminal/closure UNKNOWN сохранены. Ближайший блокер receiver/template/manifest не закрыт. [Полные свидетельства и границы](../../docs/modernization/verification/failed-owner-receiving-20261126/recovery-search-20261128/README.md).

**Уточнение B по S16 и вложениям.** Сохранённый checkpoint дал точные исторические пути `b-five-test-source-ordinary-type-candidate-v1/after/receive_fresh_full_inputs_v1.py` (125176 B / `1f45b3ef…`) и preimage в `b-five-test-source-admission-candidate-v2` (125057 B / `4cdb508e…`). Для `b-full-route-successor-candidate-v1/candidate/canonical-source-manifest-v5.json` установлены 1348 B / `e74ff2ed…`; manifest и ordinary candidate явно исключены из payload. Все 681 записи внутренней описи проверены. Дополнительно разобраны 14 прежних ZIP/GZ-вложений и сохранённый Windows ZIP: v2/v3 дали 22177 кандидатных записей / 8251 уникальный SHA-256 без точных target bytes. Два совпадения префикса 9315 — JSON-путь и timestamp, не квалифицированный template. JSON/JSONL-лимиты, повреждённый ZIP и timeout filename-поиска сохранены. Все 23 команды / 46 читателей восьми recovery-маршрутов CLOSED; три операционных FAIL остаются FAIL. Current5e producer доказан только как fixture-staging. Это уточняет адреса и границы поиска, но не закрывает receiver/template/manifest и привязку 12 Go-файлов. [Первичные записи, точные pins и ограничения](../../docs/modernization/verification/failed-owner-receiving-20261126/recovery-nested-20261128/README.md).

**Source v1 и v2 — сохранённые закрытые попытки.** V1 `d9f809e58ec1d55efb7b6a50a9ac3c42d7461835`, tree `10d889f005efafa8e0a9f273b1f3cc4fd2ac6be2`, сохраняет P02 и 39 изменённых путей A/B: 27 путей текущего #660/описи и 12 тестовых путей с 49 отсутствовавшими hunks B; шесть эквивалентных hunks сохранены. Адресный default дал 27 функциональных корней PASS; census выдал FAIL из-за старого имени `acquireStateFileObservedLease` вместо `acquireLedgeredObservedLeaf`. V2 `20807d2b0a713fff7900f3cd62b3db5561a0bdcf`, tree `62a7f688d20616941dbc08f2b8ecd8a06cc0052f`, заморожен: пять путей — один ключ census и четыре актуальных postimage #624 `beff0af24862a552a3e54360166728181c2ee00e` (ограниченный byte parser, точный JSON budget и две регрессии). Адресный census v2 снова FAIL/CLOSED: `compareOwnerInventory` показывает только первого отсутствующего владельца, теперь `tryAcquireLedgeredObservedLeaf`. Оба исходных FAIL сохранены.

**Source v3 зафиксирован:** commit `e66f5c6fab7da2a2eff16ff1f0891991ca1a839c`, tree `4df69e99dca3f808b26e6a5bf7721bdd0ba3a91c`, parent `20807d2b0a713fff7900f3cd62b3db5561a0bdcf`; native formatting postimage совпал. Полный просмотр scanner и raw `New` выявил также уже существующие P02 owner в `supervisor_lock.go`: `AcquireSupervisorLockQuietObserved`, `ReadOccupiedSupervisorLockOwner/func-lit#1`, `ObserveOccupiedSupervisorLockOwner`. Карта дополнена всеми выявленными владельцами, диагностика сообщает все расхождения за один проход. Первый подготовительный `commit-tree` без сохранённого `write-tree` завершился exit 128/CLOSED; отдельный `write-tree → commit` успешен, исходный preparation FAIL сохранён. V1 27 default PASS сохраняют только свою адресную область. На v3 последовательно завершены default census (3 корня), первая tagged-выборка (28 корней), пакет CMake и build/vet: итог `PASS: default census 3 корня/14 подслучаев, tagged 28 корней/29 подслучаев, CMake 46 корней/28 подслучаев, go build ./... и go vet ./...; 0 FAIL/SKIP, 6 исходных команд/12 читателей и родитель CLOSED; receipt a4582d8c5028fbd2546eeb650ed7f569e94d9413c01b7428b042c992a2f27045`. На этом историческом Source v3 обе полные default/tagged команды остаются NOT_RUN. Отдельный полный Source727 FAIL/CLOSED описан в начале документа и не переносится на Source52 или новый TestSource.

**Таблица 2 — шесть блоков без повторных композиций и общих прогонов после каждого патча.**

| Блок / область | Работа и существующий владелец | Зависимость и условие перехода |
|---|---|---|
| **1. Функциональные причины отказов — A, предпосылки B** | На итоговой паре завершить legacy cleanup, зависимую остановку по порту, dry-run, setup/watchdog, строгий autostart и восстановление, `WeeklyRefreshSet`, явные удаления и autorun OFF; реальные календарные `StartBoundary/Enabled` и Ready уже наблюдены 28 ноября, а полный matcher, Create/export/Ensure и установленный lifecycle остаются к приёмке. Сохранять 464 адресных PASS и отдельные setup/liveness результаты в их исходной области. Для B получить полный `receive_fresh_full_inputs_v1.py` или точные preimage + patch (1099 B / `e724dc74…`), template с полной идентичностью и canonical manifest (1348 B / `e74ff2ed…`); сопоставить его с 12 уже полученными controller/owner Go-файлами. Исторические references не заменяют payload. | Не искать main5e повторно и не собирать current controller со старым owner без `TestOnlyLateGate`. Исторические V1/FAIL/UNKNOWN/HOLD сохраняются. Изменения установленного продукта и системного планировщика требуют отдельного разрешённого контура. Функциональные остатки #671/#659 остаются у владельцев [аудита](audit-remediation-20261125.md#оставшиеся-проверки-и-порядок). |
| **2. Одна композиция — A → B, #664** | Переиспользовать Source52 и отдельно принятый ProductSource `b8d44b8c…`; не повторять перенос выбранных #660 + #669 и 38 этапов replay. Завершить общий Test-map, каноническую приёмку роли TestSource, свежие Git controls, финальную привязку и сборку P2, необходимые образы и private inputs. Сохранённые P1 build, поздние Test originals и current5e имеют собственные границы применимости. | Нужны полный согласованный controller/receiver и установленные pins. Ordinary Product, command-test Product #657 и publisher Serena сохраняют отдельные роли. Current5e проверял извлечённые main/HOLD с инертными подстановками и не квалифицировал production receiver. Не заменять целиком пересекающиеся файлы и не присваивать новым входам прежний PASS. |
| **3. Пользовательские и нативные сценарии — B** | На готовой итоговой паре принять исходный процесс, дерево, поздний возврат и читателей, read failure после подтверждённого закрытия, frozen outer HOLD и одноразовый close refusal. Установку, обновление, отмену и восстановление Product/Serena проверить в отдельно разрешённой среде; сохранить отдельные реальные journal/backend/abort/prune/provider/client consumers #643/#648/#652/#659/#671, namespace/migration/OFF и `mcproute`. Сохранить acquisition/read-close, Ready и исходный endpoint; собственный session/IPC maintenance route, отказ присвоить GUI aggregate, назначение prune и реального consumer для product enrollment; authenticated named pipe и сохранение поколения при удалении descriptor у #671/#659. | Три выбранных POSIX-корня Source52 уже прошли default/tagged: 3 корня + 7 подтестов в каждом, без FAIL/SKIP; повтор не назначать. Отдельно остаются прерванный Windows→WSL timeout/HOLD, дополнительные POSIX-сценарии, Unix/ARM64, runtimeC и настоящие сочетания OS metadata/close ошибок. Успешный WSL-маршрут не доказывает прерванный; x86-64 не закрывает ARM64. |
| **4. Одна полная кампания — B** | #664 координирует обе неизменённые обязательные default/tagged команды §4 на итоговом принятом TestSource после native-проверок и готовности необходимых Product/private inputs. Полные стандартный и тегированный API/CLI итоговой пары остаются открытыми; отдельный полный Source727 завершён FAIL/CLOSED и сохраняет собственные причины/область в начале документа. По срезу описания #664 от 19:28:45 МСК Source59f `59f618eb…`, tree `03e8488a…`, имеет default FAIL с UNKNOWN original receiver, API FAIL/CLOSED до тестов, CLI UNKNOWN/HOLD и tagged NOT_RUN; отдельный baseline24 дал 6 identity PASS. Его локальная публикация `264a0601…` задержана native gate `PGG-SCAN-FINDING` (`range-coverage`), чужие cache/captures не используются. Прежние build/vet и адресные выборки не подменяют приёмку новой пары. Результат тестов и завершение исходных owners/readers принимаются отдельно. | После относящихся к исполнению предпосылок блоков 1–3. Один принятый критерий учитывается во всех связанных направлениях. Повторять полный набор только после конкретного причинного изменения или изменённого входа; сохранять исторические full10/full11, `14af01e`/`c730cae`, scoped v1 и census v2 FAIL/UNKNOWN. |
| **5. Отложенное усиление A и остаток C** | #663 сохраняет дальнейшую передачу действительных зависимостей и общий архитектурный долг; #660 — остальных владельцев и расширенную квалификацию scheduler-поколений. Go остаётся основным путём, Rust — экспериментом. Выяснить семь нулевых отсчётов, согласовать условия остановки/закрытия Go и Rust, выполнить сопоставимое измерение и повторно оценить необходимость Rust. Переиспользовать Relay/CMake #626, POST resumption #629, опубликованный Source C, полный статический разбор a217 и результаты #627. Проверить только условные замечания a217, настоящие неподтверждённые metadata/close-сочетания, Go Reader/адаптер и совместимость. | Функциональность имеет приоритет; независимая подготовка измерений допустима на стабильных входах. Реальный Go consumer #631 сохраняет предназначенный private Source `3ebe335a2f666a5279d7fafc31a6f4dc3feedff4` и fresh original-owner admission. Уже выполненные профили не повторять без изменившейся границы. Дополнительное усиление контрактов и безопасности — после функциональной приёмки, обязательные требования — на своих этапах. Rust fmt/clippy/offline locked/native относятся к изменённой экспериментальной области и квалифицированным локальным входам. Production delta требует повторной проверки затронутой границы. |
| **6. Аудит и публикация — D** | Проверить полные собственные изменения, зависимости, конфликты, применимость результатов и ревью точных heads; сверить 13 заявок по [существующей матрице](audit-implementation-status-20261125.md#13-заявок). Публиковать результат у существующих владельцев и читать его обратно. Донор закрывается только после сохранения всего уникального кода, тестов и свидетельств. | После соответствующих результатов блоков 1–4; хвост блока 5 остаётся явным остатком, без заявления полного завершения A–D. Внешнее ревью точных heads — REVIEW_PENDING; допуска к платному/квотному запуску ещё нет. Слияния, force push и удаление ветвей не выполняются. В trash — только подтверждённо ненужные закрытые копии; активные UNKNOWN, единственные результаты и восстановление сохраняются вне него. |

**Функциональный минимум.** Защита от потери данных, чужого поколения и неизвестного эффекта обязательна в принимаемых сценариях. Снимок, совпадение XML и локальная блокировка не разрешают автоматическую разрушительную замену; явный отказ сохраняет регистрацию, но не означает успешного обновления. Сохранить текущий контракт liveness обычного setup: `CreateXMLIfAbsent` после подтверждённого отсутствия, наблюдаемое определение при drift и отказ от разрушительного rollback. У Product entrypoint, proxy/LSP/supervisor registration и runtime `--ensure-alive` проверяется граница, действительно нужная сценарию; остальные остаются в блоке 5. Явное удаление и сохранённый OFF имеют свой контракт: независимое чтение после удаления и типизированное отсутствие сохраняются, совет `autostart enable` не подменяет OFF. [Текущая опись и ограничения #660](https://github.com/applicate2628/mcp-local-hub/blob/8204d3400cbfde401850d3acd3479fb8b1450fd3/docs/qualification/install-scheduler-generation-20261123/remaining-scheduler-owners.md).

**Переиспользование результатов.** Исторические записи ниже не назначают повторную разработку уже выполненного:

- #660 `e6f1ce535db0e2b2d626fba87ae62d83fe49c2a2` содержит реальный native PASS Create/export/Ready → повторный Enable → cleanup, с получением исходных owners/readers. Running/Queued в этом срезе проверены подставными тестами; logon, запуск Product, install/upgrade/cancel/recovery и внешний конкурент этим PASS не закрыты. [Native autostart](https://github.com/applicate2628/mcp-local-hub/blob/e6f1ce535db0e2b2d626fba87ae62d83fe49c2a2/docs/qualification/install-scheduler-generation-20261123/autostart-native-roundtrip-20261126.md).
- #626: реальные consumer-профили Relay/CMake на одинаковых входах уже выполнены в порядке A–B–B–A; память, параллельность, задержки, отмены и потери сохранены у существующего владельца. #629: POST-origin resumption и настоящий SDK consumer уже приняты в адресной области; неизвестный эффект не повторяется новым POST. Это не новая задача реализации или повтор измерений, не полный Product PASS и не доказательство пользы Rust. [Владелец профилей #626](https://github.com/applicate2628/mcp-local-hub/pull/626) · [POST resumption](https://github.com/applicate2628/mcp-local-hub/blob/6808e99bacc0961fef2a511b1ae1a088f12a1e12/docs/qualification/relay-post-resumption-20261124/README.md).

- `errnoIs → Unwrap` и контексты callback адресно квалифицированы в #660: 127 событий фикстур PASS и 2 события производственной weekly-описи PASS. Доказательство связано с Windows Go 1.27.4, `x/sys v0.47.0` и десятью отпечатками SDK; на новой композиции проверяются применимость входов и опись. [Точный отчёт](https://github.com/applicate2628/mcp-local-hub/blob/b14cdeba95b2a69815d1677ee3f0dc236e8f1c79/docs/qualification/scheduler-generation-error-origins-20261123/README.md).
- В P02 уже сохранены `lockLeafLedgered`/`ReleaseAndJoin`, объединение причин `Unwrap` и регрессии #669. Source v1 удаляет только устаревшую raw-flock строку `secretsInitRecoveryOwner.locked`; две applied-записи transactional weekly уже присутствуют. Остаток census в v3 — полная карта фактических raw-конструкторов и всех её расхождений; Recovery и #669 повторно не реализуются и не переносятся.
- Точный #668 `1b7655ae…` исполнен на Linux/amd64: в каждом из двух режимов 5 корней и 15 подтестов PASS, без SKIP. Повторять этот POSIX-прогон ради даты не требуется; новые входы и другие платформы оцениваются отдельно. [POSIX](../../docs/modernization/verification/cache-owner-custody-20261126/posix-runtime-20261126.md).
- Source52 `52a2d9ef…`, tree `51258ebd…`: три оставшихся POSIX-корня исполнены 27 ноября 2026 года в default и `test_state_path_env`; каждый режим дал 3 корня + 7 подтестов + PASS пакета, 0 FAIL/SKIP. Исходные stdout и успешная WSL-квитанция перепроверены 28 ноября без повторного запуска. Подготовительный `receipt.json` сохраняет свой прежний `NOT_RUN`; он не является итогом исполнения. Эти результаты не складываются с предыдущей строкой в один прогон или одну исходную версию. [Точная область и хеши](../../docs/modernization/verification/failed-owner-receiving-20261126/recovery-20261128.md#1-posix-source52).
- #627 [`1d927f5e38b353abe841f974f65a145e2cd50411`](https://github.com/applicate2628/mcp-local-hub/commit/1d927f5e38b353abe841f974f65a145e2cd50411) опубликован и прочитан обратно: 14 файлов, raw parent/tree/body; PR остаётся Draft. Точный кандидат получил 21 Rust PASS, включая настоящий отказ `ReadFile` и три подставных cleanup-статуса. Это не доказательство настоящих metadata/close failures и не PASS Go-адаптера. Прежние 20 библиотечных PASS на `d9107679…` остаются отдельным историческим результатом. [Прежняя матрица исходов](https://github.com/applicate2628/mcp-local-hub/blob/d910767902f7e1385b97e12afdc675b0c9d27b99/docs/modernization/verification/reader-failure-matrix-2026-11-25/README.md).
- Три Recovery Namespace сценария прошли на `001648f4` с принятой временной копией PowerShell и каноническим путём Go. Переиспользовать способ и точные входы при совпадении, сохраняя прежний Store-path FAIL. Full11 отдельно обнаружил потерю внешнего controller owner; причина длительности CLI ещё не установлена. [Namespace](../../docs/modernization/verification/cache-owner-custody-20261126/powershell-namespace-20261126.md) · [full11](../../docs/modernization/verification/cache-owner-custody-20261126/source5-full11/README.md).

Одна полная кампания относится к одному принятому составу. Новый production delta, в том числе из блока 5, не наследует его PASS. Блок 6 может опубликовать конкретный функциональный результат с открытым остатком; полная готовность требует всех применимых критериев §4. Условия, обнаруженные как реальные функциональные блокеры, возвращаются в блок 1, а не откладываются под видом усиления.

### Предварительная сверка. Проверять только дрейф

- В историческом срезе 21 ноября зафиксированы master `75dbc640`, 27 голов/фактических баз, все 114 веток, 658 PR истории, тогдашние reviews/inline/conversation и check/status. Различать сообщённый старый `base.sha` PR и вершину текущей базовой ветки.
- До кода каждого пакета закрепить 1–3 наблюдаемых результата, исходники, роли образов, уже имеющиеся инструменты/кэш и границы собственного тестового пространства. Полные тесты не запускать до изоляции всех затронутых процессов и допустимости входов.
- Никакие условия ниже не разрешают установку, скачивание зависимостей, системную политику/Task Scheduler, установленный продукт, ручной CI или внешние квотные ревью. Отсутствие отдельного допуска удерживает только зависящее от него действие.

Независимые участки готовятся с отдельными рабочими каталогами и стабильными входными контрактами. #628/#659 не редактируются одновременно Windows- и измерительным пакетом; #648/#652/#643 согласует один владелец; #657 предоставляет Product-вход для canonical-entry command tests, но не поглощает Serena publisher. Нативные ресурсы и полный прогон координируются последовательно. Документальный EOF-конфликт #644 не решать потерей библиографии или переписыванием истории.

Цикл внутри пакета: наблюдаемый дефект → минимальная правка у существующего владельца → затронутые проверки и различающий контроль → собственное ревью требований, корректности, безопасности, совместимости и сложности → небольшая публикация в своём PR и обратное чтение. Независимое чтение дополняет собственное; общий gate выполняется в блоке 4. Не добавлять второй owner registry/recovery framework, пустые обёртки, дублирующие тесты и новые PR только ради этапа. Не ослаблять assertions, не скрывать FAIL пропуском и не увеличивать timeout без причины.

### Историческая справочная опись владельцев A и C

**Таблица 3 — сохранённый срез прежнего порядка, не второй действующий список задач.** Исходные результаты, P0/P1 и тогдашний остаток оставлены для прослеживаемости. Их последующие изменения отражены выше и в §6; например, прежние POSIX NOT_RUN и отсутствие a217 не описывают нынешний статус. Порядок работ задаёт только таблица 2.

| Приоритет и пакет | Владелец / зависимость | Результат и условие выхода |
|---|---|---|
| **P0 · Безопасная проверка и архитектурные границы** | #664 — компактная замена #658; #663 — архитектура; отдельные API/CLI/perftools изменения; #623 только свидетельства | 28 полезных файлов #658 сохранены; readback завершён, старый PR закрыт, ветка оставлена. Daemon dispatch исправлен до выделения root: 39 чистых случаев и реальные positive/negative helpers. API/CLI получили точный ранний допуск; реальный CLI parent выявил старую ошибку root binding и прошёл с исправлением. Проверена общая сборка/vet с 18 Go overlays. #663 перенёс 102 известных baseline записи без новой принятой задолженности; `archcheck verify` остаётся exit 1, платформенный Skip сохраняет FAILED. Новая адресная правка `d39b99db` удалила восемь пустых manifest-обёрток и только семь соответствующих baseline-записей; остальные 2403 блока побайтно прежние. Физический scan: 2663 вместо 2671; новый verify сохраняет FAILED (`New=388`, `Stale=128`, `Grown=42`, workers=72 внутри New). GUI: 68 тестовых/подтестовых PASS + PASS пакета; полные build/vet этого исходника прошли. [Новый отчёт][manifest-services]. GUI original-child/Wait завершён в адресной Windows-композиции: 10 тестовых/подтестовых PASS + 3 пакетных PASS, ожидаемый control exit1/2FAIL сохранён, build/vet успешны; [отчёт GUI][gui-owner]. В #667 version-команды получили 5-секундный контекст, общий cap 64 КиБ и WaitDelay 1 с; 13 тестовых/подтестовых PASS + PASS пакета, различающий control FAIL и полные build/vet этой композиции сохранены в [отчёте][perftools-probe]. Полные Go-наборы NOT_RUN: ещё нужны допустимые CMake/Hyperfine/oneAPI и Product/Serena fixtures; подробные причины — отчёт P0. |
| **P0 · Windows/Scheduler и управление процессом** | #660, отдельные #628/#659; сопоставление с действующим Go original owner | Адресная программная часть prune завершена в `1cffaab021686a7ae27a5ffc038f280160f96a60`: снимок на диске, классификация неопределённого `Delete`, create-only restore и передача incomplete-recovery в install/adopt; точная область проверок — контрольная точка §6 и [свидетельства][prune-recovery]. Сохранение BackendRunHold master проверено в точной композиции с 33 подменами: 26 тестовых/подтестовых PASS + PASS пакета, control с целым старым файлом даёт два root FAIL + FAIL пакета; build/vet успешны. При следующих переносах сохранять этот инвариант. SID владельца и повторное чтение определения непосредственно перед Delete уже реализованы в `368e8b6…`; это не атомарное владение поколением задачи. Продолжение `b575b2c1` сохраняет ошибки Stop и не запускает неостановленное задание: 29 новых и 25 соседних тестовых/подтестовых PASS + два PASS пакета, full build/vet согласованной композиции прошли; различающий control имеет 16 листовых FAIL. [Отчёт остановки][scheduler-stop-errors]. Различать Run/RunOwned, наблюдение и действие, SID/права, завершение оболочки и всего дерева. Затем на разрешённых собственных задачах — реальные Run/Stop/Delete, отмена, внешняя замена, восстановление и единый deadline; XML-равенство не считать атомарным поколением. |
| **P0 · Serena и актуальные Product-входы** | #632/#635/#637; #643/#646/#647/#648/#649/#650/#652/#653/#654/#655; отдельный #657 | Сохранить контрактные исправления #650/#654/#655. Обе исходные обязанности #648/#652 уже согласованы с cleanup deadline #643, опубликованы и проверены на master `75dbc640…` + 25 overlays: 21 корневой сценарий, 137 тестовых/подтестовых PASS + 6 пакетных PASS, FAIL=0, SKIP=0; build/vet прошли. Это не standalone-ветка и не сквозная установка. Текущая Serena — 2.1.0@`5e4f5cd`; PyYAML по-прежнему 6.0.2, mcp уже 2.2.0. Выбрать точный источник и выдать новый publisher и отдельный допустимый Product. В #657 уже сохранён master inventory: control 9 PASS / 2 FAIL, кандидат и current-source builder по 11 PASS. Затем исправлен единственный не-ASCII символ, нарушавший заявленный разбор PowerShell 5.1: control 3 ошибки, кандидат и композиция — 0. [Состав Product][product-inventory] и [нативный разбор][product-parser] не выпускают Product; нужны актуальные V1-входы и реальные journal/backend/abort consumers. V2 не объявлять включённым по наличию кода. |
| **P1 · Relay и реальные потребители измерений** | #629 → профиль #626; независимый #624; #628/#659 только закреплённые входы | В #624 завершена адресная регрессия отмены на terminal Read ([отчёт][cmake-terminal]); это не измерительный consumer profile. Прежние границы HTTP/SSE и parser/read/output контракты #629 сохранены ([отчёт][relay-response]). Новый инкремент проверил MCP-Protocol-Version, серверный retry и один настоящий GET-SSE/reconnect профиль: 64 корня, 250 тестовых/подтестовых PASS + 5 пакетных PASS, точные control FAIL и build/vet ([отчёт][relay-session-retry]). Далее — #626 и CMake consumer profile: пиковая/удерживаемая память, ограниченная параллельность, распределения задержек, отмена/потери у реальных потребителей. POST-origin resumption пока не реализовано. Сравнивать одинаковые входы и исправлять подтверждённую причину; не дублировать Windows-наблюдатель в измерительном пакете. |
| **P1 · Rust у настоящего потребителя** | #625 → #644 → #631; отдельный #627; действующий Go reader — #668 | Сначала выбрать Go consumer и сопоставить исходный owner/Product/CreatorIdentity/custody с уже действующим Go-механизмом. ABI1 loader требует девять экспортов; две identity-функции необязательны отдельно. Адресные stat/close/combined ошибки действующего Go reader исправлены в #668 с сохранением absence/cancel, optional digest backup и предела 16 МиБ ([отчёт][go-reader-close]); POSIX runtime остаётся открытым. У Rust #627 по-прежнему нужны собственные stat/close/combined проверки и настоящий Go-адаптер; Go-результаты на него не переносятся. Отдельный `a217c779…` в GitHub исходного аудита недоступен: получить источник, не повторять реализацию/неразрешённую v2. Rust допускается при доказанной пользе либо ином продуктовом требовании. |

**Сохранённые границы прежней приёмки.** Историческая `4c600ef4…` с supervisor stubs не доказывает новый pin Serena 2.1.0 или установленный lifecycle; успех композиции не является PASS каждой автономной головы. Unix/ARM64, сторонние SDK/PowerShell, чужой owner/token и установленный Product требуют доступных разрешённых входов; пропуск или отсутствие входа не заменяется синтетическим успехом. POST-origin resumption остаётся нереализованным; неизвестный эффект не replay.

Исходный аудит сохраняет шесть отзывов no-findings для тогдашних голов #646/#649/#652/#653/#654/#655. Они не передают одобрение новой голове или композиции и не заменяют native/full gates. Внешний квотный запуск требует отдельного допуска. Срез с 30 Draft PR и адресная сверка #643/#650/#654/#655/#657/#660/#663 сохраняют самостоятельный полезный остаток этих владельцев, без основания для закрытия; #661 не объединяется с #664 ради числа. Донорские ветки и восстановление сохраняются, trash не очищается.

## 4. Обязательные критерии приёмки

**Исторический срез аудита после #662:** новые build/vet/default/tagged, Rust/native/Product и `archcheck` в том аудите **NOT_RUN**. Последующие адресные исполнения перечислены в §6; они не заменяют эти полные критерии. В том срезе на 27 головах и master GitHub показывал 0 status и 0 check-runs: это отсутствие CI-результата, не PASS. Точное внешнее code-review без замечаний подтверждено для #646/#649/#652/#653/#654/#655; остальные 21 — REVIEW_PENDING. Статические дефекты и ограничения указаны в §2–3 и [полном аудите][audit-current].

Следующие таблицы сохраняют **исторические** точные запуски. Их FAIL не исчезает от нового отчёта, а PASS не переносится на новую голову или входы. «Четыре TestMain» в прежних квитанциях — четыре добавления #658 на тогдашней базе, а не текущая полная инвентаризация.

Нужны точный источник/diff, собственное ревью корректности/безопасности/совместимости/сложности, обязательные проверки с отказами/пропусками и внешний результат на текущем HEAD по [порядку репозитория][runbook]. Недостающий критерий не позволяет объявить готовность. Квотные проверки и ручной CI без отдельного допуска не запускаются.

**Таблица 4 — общие результаты; адресные PASS их не заменяют.** Источники: [Go recovery][recovery], [история][history].

| Источник / проверка | Сохранённый итог и причина |
|---|---|
| Исторический recovery-вход: `f755d374fab317e1037deecd5dac8ffabbcdde36` + незакоммиченная `internal/cli/gui_force_test.go` | build/vet PASS; full **FAIL 402,220887 с** (API/CLI/daemon/process); tagged API/CLI **FAIL 313,08449 с**. Это вход исходных квитанций, а не опубликованный позднее `231c80e5` и не нынешний HEAD/R24; [точная атрибуция](https://github.com/applicate2628/mcp-local-hub/blob/b1d932ea8925ef3324d539e5de006daeae65ba2a/docs/modernization/verification/completion-r22-r23-2026-11-21/audit/go-budget/README.md). |
| Новый #660: обычный full | **NOT_RUN**: нет ограждений четырёх TestMain из #658, возможен настоящий KnownFolder вне разрешённого D. |
| Новый #660: tagged API/CLI | **NOT_RUN**: изоляция есть; причина — неквалифицированные Product/entrypoint/Serena-входы и общие блокеры. |
| Смежный Scheduler R23 | Оболочка **FAILED**: 20 корней PASS, 77 тестовых/подтестовых PASS + пакетный PASS, но один `unsupported_platform` SKIP. Весь срез не PASS. |
| Проверки R24 | **PASS выбранной области:** 11 тестовых команд с `-race`, 57 обязательных выполнений корневых тестов, 270 конечных сценариев, 305 тестовых/подтестовых и 11 пакетных PASS, без FAIL/SKIP; 10 команд полного build/vet. Точная база + хешированный overlay; полные default/tagged тесты R24 **NOT_RUN**. Это не квалификация всей опубликованной вершины. |
| Проверки R25 | **PASS объявленных выборок:** 10 успешных Go-команд, 376 событий тестовых/подтестовых PASS и 10 PASS пакетов; счёт включает повторы и отклонённый эксперимент. Отдельный прежний отказ компиляции #648 v2 сохранён. Окончательные #648/#661: 82 тестовых/подтестовых PASS и 4 PASS пакетов в двух режимах `-race`; четыре build/vet успешны. Reader исходного комплекта R25: 15 библиотечных PASS; результат сохраняется отдельно. Полные default/tagged наборы **NOT_RUN**. |
| Продолжение reader #627 | Windows x64: **16/16 библиотечных PASS, без пропусков**, `--offline --locked`, 13 проверенных локальных архивов зависимостей. Проверка форматирования v2 **PASS**; первоначальный отказ форматирования v1 **FAIL** сохранён. Новый тест проверяет один реальный отказ `ReadFile` после 4096 байт при блокировке диапазона тестового файла, код 33. Это отдельная область от исходных 15 проверок R25, полных Go-наборов и продуктовой интеграции. [Источник и свидетельства][reader-followup]. |

Обязательные команды остаются `go test -count=1 -timeout 5m ./...` и `go test -tags=test_state_path_env -count=1 -timeout 5m ./internal/api/ ./internal/cli/`. Их прежние потоки получены **без `-json`/`-v`**, содержат не-UTF-8 байты. Есть напечатанные длительности пакетов/отказавших корней, но нет всех PASS/полной временной шкалы; восстановить отсутствующие интервалы нельзя. Необъяснённая пауза go-процесса не доказывает deadlock или причину в кэше.

Инвентаризация на чистом `f12932bcca6c288d062f9affd32ea58a7c9eb74f`: четыре `tools/testshards -execute=false`; API normal/tagged **3437/3443** корня, **43/44** группы; CLI **1960/1963**, **25/25** групп. В API по одному перечисленному benchmark; Example/Fuzz нет. **Тела/группы не исполнялись**, TestMain инициализировал/очищал среду. Все 3216 файлов и чистая вершина/дерево совпали до/после. Это состав, а не новый общий PASS. [Свидетельства][r22].

**Таблица 5 — завершения R22/R23 и пределы.** Полные источники, отрицательные контроли и квитанции — [неизменяемый комплект][r22]; новые запуски здесь не заявлены.

| Источник | Выполнено / предел вывода |
|---|---|
| CMake #624 `81dcf67d` | Удалены ссылки отброшенного хвоста; 3 сценария на настоящей трассе 11 827 770 байт сохранили ответ, адресные проверки/разовое измерение выполнены. Пиковая память/производственные бюджеты не доказаны. |
| Relay #629 `b3646f19` | Ожидание session ID не расходует GET-попытки SSE; различающая фикстура с атомарным счётчиком. Прежняя гонка теста сохранена. Настоящий сервер/сеть/нагрузка/срок сессии не квалифицированы. |
| Process #628 `00f120a5` | stopPending memory связана с PID/поколением/стартом при объединённом наблюдателе, без скалярного fallback после его выбора. Старый путь сохранён; реальное переиспользование PID и все native failures не доказаны. |
| #658 `1da98d1c`, `f12932bc` | Диагностика эффективной строгой политики; защищённая LSP-фикстура, фактический `-benchtime=1x` для 7 KiB/near-cap 14 MiB. Без ослабления допуска, заявления ускорения или устойчивого бюджета. |
| #660 `a6319962`, `610fb303` | Компенсация прежних шагов; при неопределённом Delete/Create сохранены причина/восстановление/adopt. Основной `-race`: 14 конечных новых сценариев, 16 PASS + пакет; контроль 16 FAIL + пакет. Нативная неопределённость/внешняя замена/пароли/вся установка не квалифицированы; смежный FAILED см. таблицу 4. |
| Linux `%`, #660 `47313f0b` | База `ba17867125b3728fb734e90b383639a3ff9175ee` + точный overlay: 13 конечных сценариев ×2, 28 PASS с родителями, 4 смежных; контроль 12 FAIL/2 PASS. systemd 257 отверг `%Z`, принял `%%Z`. Без регистрации/запуска служб; `source_commit` квитанций остаётся базой. |
| ExportXML, база `ba17867125b3728fb734e90b383639a3ff9175ee` | 2 регистрации/2 удаления/2 проверки отсутствия, 4 совпавших экспорта; отключённая hidden-задача без триггеров/on-demand. Не действие/установка/матрица владельцев. XML частный: публичные хеши без этих байтов не пересчитать. |
| Rust #625 `287a7772`, #644 `1cf5754b`, #631 `ebfa4ef3` | 53/76/20 выбранных успешных тестов. Go debug `-race` #631: **57 корней, 118 конечных сценариев, 129 тестовых/подтестовых PASS**. Не настоящий Product; `2eb7c114` изменил только README, без нового запуска кода. |

PID-only/status, hidden, положительный/отрицательный LastResult, причины отмены, guards и восстановление текущей задачи уже выполнены в прежних адресных границах. Их не возвращать в разработку. Исторические Serena/RunV5 и дерево `4c600ef` не квалифицируют новые головы PR. Полные идентификаторы и прежние пределы доступны в §8.

## 5. Что сознательно исключено

Не создавать агрегирующий PR или дублирующие ветки; не закрывать уникальный остаток по возрасту/размеру; не ослаблять входные проверки, лимиты или права ради PASS. Не внедрять Rust без решения по конкретному потребителю и измеренных критериев. Не повторять историю без нового вопроса. Сохранять нужные базы и доказательства. Эти ограничения не отменяют разрешённые переносы таблицы 1.

## 6. Отчёт по каждому шагу

**История R24/R25 до #662.** Прежние значения master и отсутствие слияний относятся к указанным датам этих этапов, не к нынешнему состоянию.

**Таблица 6 — фактический результат R24.** Полные идентификаторы, исходные протоколы и последующая сверка публикации доступны в [аудите R24][r24].

| Шаг | Результат и предел |
|---|---|
| Источники | Сохранены исходные 31 описания и метаданные. Для #639→#647, #645/#651→#643, #656→#650 обратное вычитание переноса возвращает исходное целевое дерево. Все 14 файлов #636 прочитаны из нового #637; исходный #636 остаётся предком. |
| Ревью | Выполнены собственное и дополнительные независимые разборы; применены 15 прочитанных профильных навыков. Исправлены найденные ошибки упаковщика и атрибуции исторического Go FAIL. Формальное внешнее APPROVED этим не заменяется. |
| Квалификация | Все 15 фаз завершены, 13 кандидатных Go-файлов и точные исходные деревья связаны манифестами; результаты — таблица 4. Существующие зависимости, автономный режим, записываемые каталоги на D. Нет новой квалификации установленного продукта и срока всего дерева процессов. |
| Публикация кода | Шесть однородительских коммитов: #631 `412cd353`, #635 `f639b97c`, #637 `1ebe00c5`, #643 `44f9a3a9`, #647 `dca92972`, #650 `2a273c10`. Родители/деревья и изменённые байты прочитаны обратно. #637 имеет базу #635 и 30 изменённых файлов в сравнении GitHub; старый общий предок не переписывался. |
| Закрытия | #639/#645/#651/#656/#636 закрыты **21.11.2026, 14:27:01–14:27:12 МСК**, у всех `merged=false`, исходные головы и ветки сохранены. Новых PR не создано. |
| Очередь | Фактический снимок **14:30 МСК** после закрытий: **26 открытых, все Draft**. Изменённые кодовые головы перечислены выше, база изменена только у #637; master прежний. Сверка после публикации плана и аудита приводится отдельной датированной квитанцией. |
| Архив и очистка | Архив R24: **1 778 839 байт**, SHA-256 `099f6b1a26cb99e87fc765ad9ef54370510e06d5c951e91ac4a3472dddc7500d`; 2714 файловых элементов, 2712 входных хешей и два служебных JSON. Все входные публичные байты равны исходным; размер, CRC и хеши проверены после переноса. Проверенные передаточные файлы перенесены в trash; исходные архивы и результаты сохранены. |

Запись шага: **изменение → точный источник → фактическая проверка → предел → остаток**. Различать публикацию текста, сверку байтов, тест и нативную приёмку; код оболочки, PASS корней и итог квалификации могут различаться.

### Контрольная точка #660 — восстановление при удалении устаревших задач, 21.11.2026

Адресный инкремент `1cffaab021686a7ae27a5ffc038f280160f96a60` продолжает завершённый аудит после #662; полный аудит не повторялся. Изменены порядок сохранения снимка и компенсации `pruneObsoleteServerTasks`, передача причин/имён существующему владельцу install/adopt recovery и соответствующие проверки. Новый механизм восстановления не вводился. Точный проверенный источник — `610fb30348c10be7b645b6ce43c862397b190f60` с **четырьмя подменами файлов через overlay**, а не текущий master. Отрицательный контроль: та же база и **только новый тестовый файл**. Исходные байты, команды, квитанции, архив и ограничения — [README инкремента][prune-recovery].

**Таблица 7 — результаты адресного prune-инкремента.** Новая выборка содержит шесть корневых тестов и **13 конечных сценариев**. Числа 18/106 ниже — события тестов и подтестов; пакетные события указаны отдельно. Сценарии не складываются с этими событиями.

| Проверка | Результат и предел |
|---|---|
| Отрицательный контроль | Ожидаемый **FAIL**, exit 1: **18 FAIL + 1 FAIL пакета**, без пропусков; совпали диагностические маркеры дефекта. |
| Исправление, та же новая выборка, `-race` | **PASS**, exit 0: **18 PASS + 1 PASS пакета**, без FAIL/SKIP; те же 13 конечных сценариев. |
| Соседняя выборка, 31 корневой тест, `-race` | Команда exit 0: **106 PASS + 1 PASS пакета, 1 SKIP**. Обёртка **FAILED**, `completed=false`; общий квалифицированный PASS не заявлен. |
| Полные `go build ./...` и `go vet ./...` с overlay | Обе команды **PASS**, exit 0, на `610fb303…` с четырьмя подменами. Это сборка и статический анализ этой композиции, не полные тесты и не проверка master. |
| Полный обычный Go-набор | **NOT_RUN**: не квалифицированы все TestMain/helper входы и безопасная изоляция на этой ветке. |
| Полный tagged API/CLI-набор | **NOT_RUN**: не квалифицированы Product/entrypoint/Serena и остальные общие входы. |
| Нативный Task Scheduler, установленный Product, композиция с master | **NOT_RUN**; адресные тестовые подстановки этих условий не закрывают. |

Единственный SKIP — `TestExecuteInstallToRollbackBackendCompatibility/unsupported_platform`, существующая проверка Linux/macOS, пропускаемая на Windows. Обёртка не допускает пропусков: отказ квалификации сохранён, тест и критерий не ослаблялись. Собственное и независимое чтение выполнены; внешнее ревью точной опубликованной головы остаётся открытым. PR остаётся Draft.

Открыты нативные Run/RunOwned/Stop/Delete, права/SID и учётные данные восстановления, отмена и единый срок жизни всего дерева, внешняя замена, хранение снимков, сквозная установка/восстановление, полные default/tagged проверки и композиция с master с сохранением `BackendRunHold`. Равенство XML не доказывает атомарность или поколение задачи; зафиксированный `settled` относится к непосредственному дочернему процессу, а не всему дереву. Ограничение наблюдений среды, включая изменение Git между замерами, сохранено в [README][prune-recovery]. Исторические FAIL/NOT_RUN таблиц 4–5 и условия остальных пакетов §3 остаются без изменений.

Публикация #660 прочитана обратно: все семь файлов, включая архив свидетельств, совпали побайтно; коммит имеет одного родителя `610fb303…`, продвижение ветки выполнено без force push. После публикации собственная неактивная рабочая копия в `wave-work` перемещена непосредственно в trash: совпали 4 128 файлов, 297 каталогов и контрольная сумма полного содержимого, исходный путь отсутствует. Перед переносом не обнаружено процессов с точным путём этой копии в доступной командной строке; это наблюдение не является гарантией жизненного цикла всего дерева. Вспомогательный каталог проверки также перенесён после сохранения результатов вне trash. Общие кэши и чужие рабочие области не перемещались; trash не очищался. [Квитанция публикации и переноса](prune-recovery-closeout-20261121.json) сохраняет точные пути, время, состав публикации и границы проверки. Слияния PR и удаления веток не выполнялись.

### Контрольная точка P0 — сохранение #658 и адресные входы тестов, 21–22.11.2026

**Изменения и источники.** Точный перенос 28 файлов: `858812988833a84368c60fba1540ae601155fa71`; daemon dispatch и две опции PowerShell: `97ff6da0c428a8c30f1952da470e3ff033a740e4`. Обычная ветвь daemon TestMain и прежний validator сохранены побайтно. API-код: `4177993228bd70c95d61f0e35fe1d8f5b5f2f1ee` (5 файлов), CLI: `9ece512541ef7963660f82a8b5fa54cac8fc97e0` (8), stdout-фикстура: `43a43d4db9ce4100657705e4e98fa33cd6e9f565` (2). Составные запуски используют физическую базу и точные подстановки; не считать их самостоятельной квалификацией каждой головы.

**Что действительно выполнено.** Daemon: 39 подтестов, корень и пакет — 41 PASS без FAIL/SKIP; реальный control оставлял один root, кандидат — ноль, неправильные вызовы и missing fixture отказали до выделения. API: 22 PASS; cooperative vault control/candidate различают лишний root. CLI: 80 PASS классификатора, два настоящих parent-теста PASS, 14 PASS leaf-проверок; отрицательный контроль действительно дал Go exit 1 и два FAIL. Stdout-фикстура: корень и пакет PASS с закреплённым MSYS Bash. На исходной базе с daemon overlays, сохранённой базе и общей композиции 18 выполнены три пары build/vet, все exit 0. Первоначальный отказ форматирования и API proof до helper-launch сохранены.

**Архитектура.** [#663 на `1cabce12655f810b742e6c31369441cacd72573c`](https://github.com/applicate2628/mcp-local-hub/pull/663) сохраняет 2308 нетронутых baseline блоков; перенесены 102 известных fingerprints, удалена одна устаревшая file-budget запись. Verify после переноса: New389, Stale128, Grown42, workers72, exit1. Адресные race-пакеты:278 тестовых/подтестовых PASS +2 пакетных PASS и 1 Unix-only SKIP, поэтому wrapper FAILED. Полная сборка/vet этой точной архитектурной композиции прошла; это отдельная область от 18 P0 overlays.

**Остаток и порядок.** Допускаемые GUI original-child/Wait правки завершены в описанной адресной области [отчёта GUI][gui-owner]; производственный PID-owner и все GUI worker joins остаются открытыми. Композиция #648/#652 с cleanup deadline #643 выполнена и квалифицирована в описанной адресной области; доноры закрыты после readback. Подготовить квалифицированные Product/Serena входы и реальные внешние инструменты до полных Go-команд. Продолжить независимые Relay/CMake consumer и Rust owner работы по таблице 3. Не выполнять установки, Task Scheduler, изменение Windows policy, внешний квотный запуск или ручной CI без отдельного допуска. Не закрывать полные R16/R17 и продуктовые критерии по этим адресным PASS.

**Публикация.** #664/#665/#666/#667 опубликованы и прочитаны обратно: соответственно 32/8/11/4 файла исходных различий. Затем #664 получил отдельную квитанцию readback. #658 закрыт без слияния после доказательства сохранения всех 28 полезных payload; ветка `docs/agents-canonical-plan-20261117` осталась на `f9966f008aed4d0cfa80d88cc80c12d08e03634f`. Отчёты и архивы находятся у соответствующих владельцев; фактическая очередь после закрытия — 31 Draft PR. Проверка SHA/ZIP и собственное ревью выполнены; внешний review новой головы и обязательные full Go остаются открытыми.

### Контрольная точка Serena — исходные владельцы и сохранение доноров, 22.11.2026

Кодовый коммит `4ce944d291663f117b2df6d5b2042f543a9c04ba` имеет единственного родителя `44f9a3a9332c716fcd5dba5c7098df5cbf1d3c60` и tree `d0493719ec58b8b737d25a95316bbf65122b0d2c`; к #643 добавлены 18 Go-путей (8 новых, 10 изменённых), 7 остались прежними. Полные donor trees пересчитаны, все 628 non-Go leaves и 109 docs/plans совпадают; потерянной донорской дельты нет. Собственное полное ревью и независимые source-review сохранены.

Физический master `75dbc640…` с 25 хешированными overlays: 11 завершённых фаз с форматированием, шесть race-выборок и 21 корневой сценарий, 137 тестовых/подтестовых PASS + 6 пакетных PASS; FAIL=0, SKIP=0. Windows native files, readonly hardlink и no-child Job/pipes проверены; UV/Python/installed Serena не запускались. Компиляция — 47,050 с, build — 17,993 с, vet — 23,794 с. Полные Go, новый publisher/Product, реальная установка и весь lifecycle остаются NOT_RUN или открытыми.

Публикация `ebc3735b…` прочитана обратно: 31 текстовый файл (25 Go + 6 docs), 32 пути полного PR diff; ZIP — 2 293 451 байт, SHA-256 `5fa49f768a4bd8856bea9775109989c896b437a77b3f88292d5e26322e0bb844`, 205 вложений. Его внутренний архив 11 фаз содержит 1593 вложения. Отдельный commit `daaa04c1…` сохраняет readback. #648/#652 закрыты в 00:46:53 и 00:46:56 МСК без слияния; ветки неизменны. Квитанция и очередь из 29 Draft PR — ссылка в начале плана. Внешнее ревью новой головы и полные критерии остаются открытыми.

### Контрольная точка GUI — исходный helper и различимый отказ, 22.11.2026

Код `8f6a89b491c3dca11830688b8b158bf973b19363`, дерево `a354fa2d72b85b851176c073a99a6f97c651276b`, продолжает #664 двумя Go-файлами. Физический источник `858812988833a84368c60fba1540ae601155fa71` + четыре точных overlay включает ранее опубликованный daemon dispatch и GUI-инкремент. Три корня с `-race`: 10 тестовых/подтестовых PASS + 3 пакетных PASS, FAIL=0, SKIP=0. Compile/build/vet успешны. Контроль с no-op остановкой сохраняет первоначальную cleanup/Wait и дал Go exit1, FAIL теста и пакета; обе диагностики и завершение исходного helper проверены. Это не PASS контроля.

В двух native-положительных сценариях и контроле использован заранее наблюдённый PowerShell с закреплённым образом, без профилей, с D-only состоянием и исходным Process/единственным Wait. Реальный Rewrite достигает loopback GUI и чтения HKCU. Новая проверка не доказывает production kill по PID, всех работников GUI или срок жизни дерева. Полные Go/product и POSIX остаются NOT_RUN. Исходники, все девять фаз и архив: [отчёт GUI][gui-owner].

### Контрольная точка CMake — отмена на terminal Read, 22.11.2026

В #624 кодовый commit `074f8232731cffa7fb39e7defbaf7e20ee5e5be6`, tree `e4ef93c843ec3342c4a6d564e7f5ad88e9b3b021`, продолжает исходный `81dcf67db013ba2879878c2ee6fe07aa0bb4aec3` двумя Go-файлами. Пять строк проверяют контекст после успешного разбора перед построением индексов. Сохранены прежняя ошибка разбора и очистка отброшенных ссылок. Новая регрессия сравнивает полный внутренний и публичный JSON-результат в восьми случаях; EOF — конец файла — и Close наблюдаются ровно по одному разу.

Физическая база master `75dbc640…` плюс пять overlays, Windows/amd64 Go1.27.4: отрицательный control сохраняет Go exit1, 4 live PASS, 4 canceled FAIL, FAIL корня и пакета; SKIP=0. Исправление и четыре соседних корня с `-race -count=1 -timeout=30s -parallel=1`: 19 тестовых/подтестовых PASS +1 пакетный PASS, FAIL=0, SKIP=0. Форматирование, обе race-компиляции, build/vet затронутого пакета прошли. Полные Go и измерения не запускались.

Публикация `5a948076bad4b9b7aa409f2aa46562b9cbe323fd` и отдельный readback commit `5ee707f388dbcdd448d910ab7c2c65b4cdad0424` проверены: девять текстовых файлов побайтно, все 21 Go-файл опубликованного пакета равны квалифицированной композиции, архив совпал по локальному Git blob, ответу create_blob и опубликованному дереву. Второе скачивание бинарного ZIP не заявляется. Внешний ZIP 647455 байт, SHA-256 `5444b8c4825034fa8a0fa2936a20a1f9a98d12a75698b89772a8c03238021e67`, 21 член; внутренний содержит 1148 членов и восемь terminal phases. Отдельно сохранена локальная ошибка лишнего LF при копировании manifest; удалённый оригинал не менялся. [Полный отчёт][cmake-terminal], [публикационная квитанция](cmake-terminal-closeout-20261122.json).

Самостоятельная полная голова старой ветви не исполнялась; проверена указанная композиция на master. Пиковая/удержанная память, параллельность, задержки, доставка/удержание настоящим MCP-потребителем и более поздняя отмена при построении индексов остаются открытыми. PR остаётся Draft, внешнее ревью опубликованной головы ожидается; адресные PASS не закрывают общие критерии.

### Контрольная точка — perftools, Relay и композиция Scheduler, 22.11.2026

Продолжение выполнено у трёх существующих владельцев без нового PR или слияния. **Таблица 8 — точная область результата.** События PASS/FAIL пакетов указаны отдельно от событий тестов и подтестов.

| Владелец и опубликованная вершина | Результат и точный источник | Проверки и остаток |
|---|---|---|
| #667, `1eb934595d3c21954d0bddb934be57a3fe3138cf` | `probe` выполняет найденный путь с контекстом 5 с, общим stdout/stderr cap 64 КиБ и `WaitDelay` 1 с. Сохранены объединённый поток, извлечение первой строки и публичные типы. Источник `99dd76ccd453ccd56d9adbcd6f4d4d06ce5cb57c` + два точных Go-overlay. | 13 test/subtest PASS + PASS пакета, 0 FAIL/SKIP; build/vet всего дерева exit0. Конечный control с неограниченным захватом сохраняет 4 PASS и 3 overflow FAIL + FAIL корня/пакета, exit1. Контроль оставляет context/WaitDelay и не является запуском целиком старого probe. 209 raw файлов сохранены в [отчёте][perftools-probe]. Внешние инструменты, полные Go и завершение потомков не квалифицированы. |
| #629, `f11cd6cf1f4031f3a2d7db60fb5d4edf19d0a4da` | Конечные HTTP-тела и суммарные data одного SSE-события ограничены 4 МиБ; причины parser/read/output сохранены; валидный JSON компактизируется в одну строку; POST redirect не повторяет действие. Курсор фиксируется после завершённого и успешно принятого события; MCP priming/control события учтены. Источник `858812988833a84368c60fba1540ae601155fa71` + 16 подмен, дерево `fcd2ad6bce89c71a180973c8f0a65b912899fdc5`. | Уже завершённые 12 фаз восстановлены и проверены, не повторялись: 25 корней ×2, 204 test/subtest PASS + PASS пакета, пять control exit1 с настоящими FAIL. Довыполнены 17 соседних корней: 36 test/subtest PASS + PASS пакета; полный tagged build/vet exit0. Raw-архив: 219 индексированных файлов + inventory, всего 220 обычных файлов; [отчёт][relay-response]. Реальный consumer, retry/header, общая память/задержки/потери и полные Go открыты. |
| #660, `0bdb725ed261c532eba07d645c2a14880d12b9fd` | Опубликованы только четыре docs/evidence файла. Master `75dbc640…` + все 27 Go-файлов #660 + пять API helper файлов #665 + новый тестовый файл = 33 подмены. Единственный пересекающийся install-файл сохраняет master и добавляет только recovery guard. Два новых hold-теста остаются неактивными overlays в архиве. | 10 корней + 16 подтестов PASS + PASS пакета, 0 FAIL/SKIP; full build/vet композиции exit0. Целый исторический install-файл в control даёт два root FAIL + FAIL пакета. Это риск неверного whole-file overlay, не доказанная ошибка обычного Git merge. 75 архивных файлов и все 3270 исходных blob сверены; [отчёт][scheduler-hold]. Реальный Scheduler, полные Go, весь lifecycle и SID-владелец остаются открытыми. |

Собственное ревью кода и условий выполнено; дополнительные внутренние проверки независимо пересчитали raw-события и хеши. До запуска perftools исправлены два oracle отмены и запись отказа runner; после readback уточнено только имя `ToolCatalog` в документации. В Scheduler уточнено «пересекающийся», без заявления Git-конфликта. В Relay явно различены 219 индексированных файлов и 220 членов архива. Продуктовый код не менялся ради документальных уточнений и тесты из-за них не повторялись.

Публикации прочитаны обратно: шесть файлов #667, десять #629 и четыре #660 совпали побайтно; однородительские коммиты продолжили исходные ветки без force push. Отдельная квитанция сохраняет refs, составы, снимок 29 Draft PR и фактический trash-first перенос собственных неактивных Windows-копий. Общие кэши и старые рабочие области не включаются в cleanup. Внешние квотные исполнители, CI, установки, реальный Scheduler и установленный Hub не запускались.

Три собственные Windows-копии перенесены напрямую в trash: до/после совпали **12 977 файлов, 845 каталогов с учётом трёх корней и 812 386 316 байт**, а также инвентари содержимого. Исходные пути отсутствуют. Для Scheduler сохранены остановка до переноса из-за mtime временного каталога, отдельный отказ проверки SHA нормализованного текста и окончательная квитанция единственного переноса по точным байтам. Наблюдение доступных командных строк не объявляется общей гарантией завершения всех процессов. [Полная квитанция и архив](continuation-closeout-20261122.json) сохраняют эти границы.

Это не полная приёмка трёх самостоятельных веток. R24/R25 остаются завершёнными в своей прежней опубликованной области; их исторические FAIL/SKIP и ограничения не переименовываются. Следующие результаты определены таблицей 3.

### Контрольная точка — Go reader, Relay и привязка P0, 22.11.2026

Второй адресный инкремент сохраняет самостоятельные обязанности: новый #668 исправляет конкретный дефект действующего Go reader; #629 продолжает своего прежнего владельца. Rust #627 и Serena #643 не изменялись ради этого исправления. **Таблица 9 — фактические результаты новой композиции.** Пакетные события не включены в числа тестов и подтестов.

| Владелец и опубликованная вершина | Изменение и точные входы | Фактические проверки |
|---|---|---|
| #668, `1b7655ae9a0dec7d6821d8419087fd92ccadbb62` | Четыре производственных и четыре новых тестовых файла. Передача native-владения предшествует закрытию прежнего родителя; первичная и close-причины сохраняются, ошибочное закрытие очищает и не выдаёт результат, два потребителя принимают только чистое отсутствие. Физический `858812988833a84368c60fba1540ae601155fa71` + пять API-входов #665 + восемь candidate-файлов = 13 overlays. Контроль содержит частные точки подстановки и прежние ошибочные ветви; он не является неизменённым master. | Windows `-race`: 8 корней и 22 подтеста — **30 PASS + PASS пакета**, 0 FAIL/SKIP. Контроль: **6 тестовых/подтестовых FAIL + FAIL пакета**, exit1, 0 PASS/SKIP. Полные build/vet этой композиции exit0; Linux `go test -c` exit0, **Linux runtime NOT_RUN**. Сохранены отсутствие/отмена, необязательная SHA-256 резервной копии и cap 16 МиБ. Прямой POSIX-вызов `StateFileReadError.Is(os.ErrNotExist)` теперь признаёт native open-missing; обычные `errors.Is/As` сохранены. Ошибки stat/close заданы тестом после успешных native-операций на своих файлах; реальные отказы операционной системы не квалифицированы. [Полный отчёт][go-reader-close]. |
| #629, `4b6ec39930cb5a0498dba068b99dbf29ba7129b7` | Шесть Go-файлов поверх прежнего `f11cd6cf1f4031f3a2d7db60fb5d4edf19d0a4da`: согласованная версия MCP, принятие сессии после завершённого stdout-кадра и серверный интервал GET-SSE. Физический `858812988833a84368c60fba1540ae601155fa71` + 18 Relay-путей + два daemon TestMain-входа = 20 overlays. | Windows `-race`: **64 различных корня**, каждый один раз; **250 тестовых/подтестовых PASS + 5 пакетных PASS**, 0 FAIL/SKIP. Четыре контроля: **13 PASS и 57 FAIL тестов/подтестов + 4 FAIL пакета**, 0 SKIP; все ожидаемые имена и диагностические строки совпали. Build/vet этой композиции exit0. 12 фаз и 2400 файлов сырых свидетельств сохранены в [отчёте][relay-session-retry]. |

Настоящий потребитель Go SDK (Software Development Kit, комплект разработки) прошёл конечный сценарий основного GET-SSE: **32 сообщения отправлены и 32 доставлены**, два GET; сервер задал **75 мс**, наблюдённое ожидание повторного GET — **76,0908 мс**. Это одно функциональное наблюдение, не измерение пиковой/удерживаемой памяти или распределения задержек #626. **Возобновление SSE-потока, начатого POST, не реализовано**; повтор исходного POST с неизвестным эффектом не допускается. Измерительный остаток #626 и CMake остаётся в таблице 3.

**P0 — сохранение архитектурного результата.** Повторное чтение и [привязка источников](archguard-source-binding-20261122.json) не меняют исходники и не являются новым запуском `archcheck`. Сохранённая квалификация #663 на `1cabce12655f810b742e6c31369441cacd72573c` относится к исполненному источнику `8a13085cbae24e18c2d7c2918b0241ab743dc729`, а не к текущему master или новой Reader/Relay-композиции. Она остаётся **FAILED**: `verify exit1`, **389 New** (новые относительно baseline нарушения), **128 Stale** (устаревшие baseline-записи), **42 Grown** (выросшие нарушения); **72 workers входят в 389 New** и не прибавляются к ним. Прежний Unix-only SKIP сохранён. Нового обоснованного исправления анализатора в этом инкременте не установлено; ослабления gates или массового rebaseline нет.

**Публикация и очередь.** Reader-коммит имеет единственного родителя `75dbc6406123e22468f168b861d5e0622c9d5769`, Relay-коммит — `f11cd6cf1f4031f3a2d7db60fb5d4edf19d0a4da`. Readback подтвердил 13 и 11 публикационных файлов соответственно. Свежая очередь — **30 PR, все Draft**; master неизменён, доноры не закрывались. Собственное и независимые внутренние ревью кода, исполнения и пакетов публикации выполнены; **внешнее ревью точных опубликованных голов PENDING**. Полные стандартные/tagged Go-тесты — **NOT_RUN**; реальные Scheduler/installed Product/Serena критерии не выполнялись. Эти результаты не квалифицируют целиком самостоятельные головы или будущую композицию PR.

**Windows-копия перенесена непосредственно в trash.** До и после совпали **7 042 файла, 483 каталога с корнем и 136 416 620 байт**; SHA-256 полного инвентаря — `b1aa86d07921e9589f2c9815c95702f54b2da05bee88392babe62154e914ee17`. Исходный путь отсутствует. Две проверки доступных командных строк не нашли точного пути; 180 строк были недоступны, поэтому общей гарантии покоя системы нет. Проверены 20 итоговых квитанций и 706 записей завершённых дочерних команд. Helper и публикационный input закреплены; до исполнения исправлены два замечания ревью об учёте formatter-журналов и shell-разделителей. Обязательные квитанции и восстановление сохранены вне trash; общие кэши и старые рабочие области не перемещались, trash не очищался. Точные данные — [квитанция Reader/Relay](reader-relay-closeout-20261122.json). **Локальная уборка также завершена после обратного чтения `fcca94575b94cebcc0b9bc99b9e8250d28858d0b`.** Шесть собственных каталогов перенесены непосредственно в trash. До и после совпали **7 224 файла, 288 каталогов с шестью корнями и 234 260 451 байт**; SHA-256 полного инвентаря — `d4faea10999d16511709c0e891af9561342137b6be5043815eb0edef8ff88ea5`. Все шесть исходных путей отсутствуют; обязательные результаты и восстановление остались в `publication`. Два наблюдения видимого пространства `/proc` не обнаружили ссылок на эти каталоги в доступных аргументах, рабочих каталогах, исполняемых файлах и дескрипторах. Повторно проверены 77 закреплений сохранённых результатов. Наблюдения не дают атомарной гарантии покоя всей системы; шесть переносов выполнены отдельно. Полная квитанция с инвентарями, исходником helper и ревью — [свидетельства локальной уборки](reader-relay-local-cleanup-20261122.json). Удаление и очистка trash не выполнялись.

### Продолжение P0 — manifest, Scheduler и Product, 22.11.2026

**Таблица 10 — новые завершённые результаты у существующих владельцев.** События PASS/FAIL пакетов указаны отдельно от событий тестов и подтестов.

| PR и публикация | Реальное изменение | Исполнение и предел |
|---|---|---|
| #663, `d39b99db427eee026af12f8120c24477a2d9612a` | Восемь manifest-интерфейсов используют уже принадлежащий серверу `s.api`; пустые перенаправляющие типы удалены. Удалены семь исчезнувших baseline-записей, остальные 2403 блока и заголовок сохранены. | Материализованный `1cabce1…` + два файла: 46 корневых GUI-тестов, 68 тестовых/подтестовых PASS + PASS пакета с `-race`, FAIL/SKIP=0; полные build/vet exit0. Scan 2671 → 2663, восемь удалённых fingerprint и ноль новых; verify **exit1/FAILED**, New388/Stale128/Grown42/workers72. [Архив и точные исходники][manifest-services]. |
| #660, `b575b2c1c44c03bd14da281f8b81f50c6aec4bb9` | В четырёх legacy-операциях Stop/StopAll/Restart/RestartAll ошибка Scheduler.Stop сохраняется у задания и прекращает его повторный запуск. Адресный Restart сохраняет stop intent; остальные задания обрабатываются. Предшествующие SID и pre-delete проверки сохранены. | Физическая `8588129…` + 39 прежних замен и новый тест = 40 Go-overlay записей. Control: 8 test PASS / 21 test FAIL + FAIL пакета, включая 16 листовых отказов; кандидат 29 test PASS + PASS пакета; соседи 25 test PASS + PASS пакета, в том числе оба BackendRunHold. Полные build/vet exit0. Это не нативные действия Task Scheduler или самостоятельная квалификация всей ветки. [Отчёт][scheduler-stop-errors]. |
| #657, `477f6e3f66eca482e2267351af3535c62db8ebb2` → `f20bc4ae5a369e7c0be0f7ad4a0f0ba9ea758a57` | Перенесено точное относительное сравнение состава Product. Затем длинное тире в одной диагностической строке заменено ASCII-дефисом для заявленного PowerShell 5.1; inventory guard и source versions сохранены. | Inventory: control exit1/9PASS/2FAIL, кандидат и master-builder композиция по 11 PASS. Native ParseFile на Desktop5.1/Windows1251: исходник 477f имеет три ошибки, оба новых входа — ноль. Скрипт builder не исполнялся; нативный Product не выпускался. [Inventory][product-inventory], [разбор скрипта][product-parser]. |

**Уборка этого продолжения подтверждена отдельно.** На Windows шесть собственных рабочих и контрольных каталогов перенесены непосредственно в trash: 6 852 файла, 552 каталога, 144 220 102 байта; полные описи до и после совпали, исходные пути отсутствуют. Затем локально перенесены шесть временных каталогов: 3 608 файлов, 264 каталога, 67 121 830 байт, без символических ссылок. Обе локальные описи содержат по 3 872 записи и совпали полностью. Рабочий `mcphub-base` и обязательные финальные результаты сохранены вне trash для оставшихся этапов. Два наблюдения локального видимого пространства `/proc` видели только один другой процесс; совпадений с освобождёнными путями не было, общей гарантии покоя всей системы это не даёт. Важные исходники и доказательства были опубликованы и прочитаны обратно до переноса; удаления и очистки trash не было. [Квитанция локальной уборки](p0-continuation-local-cleanup-20261122/local-cleanup.json), [полные описи](p0-continuation-local-cleanup-20261122/local-cleanup-inventory.jsonl.gz), [подтверждение первого коммита плана](p0-continuation-local-cleanup-20261122/plan-publication-readback.json).

**Различение завершённого и оставшегося.** Прежняя формулировка «нужно уточнить SID» больше не описывает код: разрешение и сравнение полного SID плюс повторный XML-export уже опубликованы в `368e8b6cb8e95d9e5ebbf9305f75aa740991b1ab`. Нативные права, RunOwned/Stop/Delete, внешняя замена, отмена и единый срок завершения остаются открытыми. Сравнение XML до действия само по себе не доказывает атомарное владение поколением.

Serena #643 сохраняет самостоятельные generation/build-constraint/cleanup обязанности, #650 — endpoint digest и исходные бюджеты запросов/закрытия, #654 — точный предел Ready readback, #655 — finalizer до локальной отмены. Их прежние тесты не переносились на общий installed lifecycle. Полностью поглощённых новых доноров не найдено; [адресная сверка](continuation-scope-audit-20261122.md) фиксирует исходные ревизии и границы вывода.

Собственное ревью исходников, тестов, безопасности, совместимости и сложности выполнено; независимые чтения дополнили его. Исходные ошибки fetch, кодировки проверочного стенда, запуска оболочки и первой проверки формата Git при cleanup сохранены в соответствующих квитанциях. Они не переименованы в успешные тесты. Публикационные коммиты имеют по одному родителю и проверены обратным чтением. [Составы, публикации и подтверждённые переносы в trash](p0-continuation-closeout-20261122.json) сохранены отдельно; общие кеши, исторические рабочие области и ветви не удалялись, trash не очищался.

Полные default/tagged Go-наборы, новая сквозная Serena/Product квалификация, оставшиеся измерения и актуальные внешние ревью остаются открытыми. Этапы A–D полностью не закрыты. Нового PR, слияния, force push, установки зависимости, изменения политики, запуска ручного CI или внешнего квотного ревью в этом продолжении нет.

<a id="p0-next-results-20261122"></a>
### Продолжение P0: LSP, snapshot Scheduler и приём wrapper Serena

**Таблица 11 — точные результаты нового инкремента.** Числа в ячейках — события тестов и подтестов; пакетные события указаны отдельно. Отрицательные контроли должны различать старое поведение. Архитектурный FAILED — незакрытый барьер, а не отрицательный контроль.

| Владелец и исправление | Различающий контроль | Кандидат и смежные проверки | Область и открытый остаток |
|---|---|---|---|
| **#663, LSP (Language Server Protocol)** | 1 PASS / 2 FAIL, отдельно FAIL пакета | 6 PASS + PASS пакета, без FAIL/SKIP; build/vet всего источника прошли | Точный `d39b99d…` плюс четыре файла. Scan 2663 → 2661; baseline 2403 → 2401, ровно два удалённых блока. Общий барьер FAILED. Полная архитектура и жизненный цикл не закрыты. |
| **#660, допуск снимка до upgrade** | 9 PASS / 20 FAIL, отдельно FAIL пакета; 17 падающих конечных сценариев | 29 PASS + PASS пакета, смежные 12 PASS + PASS пакета, без FAIL/SKIP; build/vet прошли | Физический `8588129…` с 41/42 подменами Go для контроля/кандидата. Две ветви восстановления продолжают отбрасывать ошибки ImportXML; принудительная перезапись и владение поколением открыты. |
| **#655, приём wrapper и код bind-отказа** | Контроль доказательства: 23 PASS / 4 FAIL + FAIL пакета. Контроль кода выхода: 20 PASS / 7 FAIL + FAIL пакета | 27 PASS + PASS пакета, смежные 7 PASS + PASS пакета, без FAIL/SKIP; build/vet прошли | Физический `8588129…` с 15 подменами и согласованным CLI TestMain #666. Контроли меняют по одному оператору кандидата. Настоящие child/consumer-intent/Ready/supervisor и установленный Product не проверены. |

Сохраняются исходные журналы, полные составы подмен, точные терминальные события и контрольные суммы: [LSP][lsp-router-owner], [Scheduler][scheduler-upgrade-snapshot], [Serena][serena-wrapper-receipt]. Проверка ZIP охватывает 148, 114 и 78 payload соответственно, не считая manifest.json. Неудачная первая подготовка из-за изолированного импорта Python сохранена отдельно: она исправлена до запуска тестов и не скрыта как успешная попытка.

**Завершение этого инкремента.** После публикаций и проверки сохранённых копий собственная Windows-папка перенесена прямо в trash: **6 903 файла, 570 каталогов, 138 166 293 байта**, полный инвентарь до/после совпал, исходный путь отсутствует. Ещё **29 временных транспортных файлов и 14 каталогов**, 5 177 056 байт, перенесены отдельно. Папка `wave-work/mcp-p0-next-closeout-20261122-e51f` содержит обязательные квитанции и восстановление вне trash.

Локальная завершённая копия также перенесена в trash: **1 579 файлов, 159 каталогов, 53 912 420 байт** совпали до/после; исходный путь отсутствует. Все её файловые байты предварительно сохранены и прочитаны из отдельного recovery-архива вне trash. Рабочий `mcphub-base`, прежние результаты и общие кэши сохранены. Удалений, принудительного завершения процессов и очистки trash не выполнялось. Наблюдения процессов ограничены доступными командными строками; отсутствие всех скрытых процессов и завершение всего дерева не заявляются. [Квитанции и контрольные суммы](p0-next-closeout-20261122.json) · [полный архив свидетельств инкремента](p0-next-evidence-20261122.zip).

> **Исторический срез:** действующий порядок A–D и переиспользование последующих результатов заданы в [§3](#3-порядок-выполнения). Ниже сохранены остаток на 23 ноября и его исходные статусы; он не является вторым текущим списком работ.

<a id="p0-next-residual-20261122"></a>
### Остаточный план после адресных исправлений P0, 23 ноября 2026 года (МСК)

Это продолжение порядка §3. **Этапы A–D открыты.** Завершённые ниже ограниченные шаги не требуется выполнять заново; их результаты относятся к закреплённым исходникам и условиям. PR — запрос на включение изменений; Draft означает черновик. Время исходных квитанций приведено в UTC, всемирном координированном времени; текущая дата этого плана — московская.

**Навигация:** [исходная точка](#p0-next-basis-20261122) · [A — производственные контракты](#p0-next-a-20261122) · [B — сквозная квалификация](#p0-next-b-20261122) · [C — измерения и Rust](#p0-next-c-20261122) · [D — итоговый аудит](#p0-next-d-20261122) · [источники](#p0-next-sources-20261122).

<a id="p0-next-basis-20261122"></a>
#### Исходная точка: что уже сделано

- **GUIOwnerLifecycle / #663, сохранённый `65fea0b567a80f8793ccd417e9503c674e340f72`.** Владелец получает зависимость политики при приобретении исходной блокировки, до публикации записи и до создания `Server`. Обычный и reservation-пути сохраняют порядок resume → проверка политики и освобождение settings → публикация. Сохраняются прежние 19 именованных PASS плюс пакет, смежные 7 плюс пакет и различающий отрицательный контроль. Этот участок не переписывался в новом проходе. [4](#p0-next-source-4)
- **Client-install preferences / #663, `67f89401c31736399c84d866828241db8c12d8cb`.** Зависимость двух операций чтения/изменения удерживается конкретным `Server` и передаётся из его действительного `s.api` в `NewServer`. Два глобальных тестовых переключателя и два создания API во время запроса удалены. Восемь корней и шесть подтестов дают 14 именованных PASS плюс пакет, SKIP=0; отрицательный контроль общей зависимости различает три ошибочных выбора. Полные build/vet завершились с кодом 0. Из baseline удалены ровно четыре исчезнувших нарушения; остальные 2397 блоков, заголовок и пределы сохранены побайтно. Общий архитектурный барьер по-прежнему FAILED: New=387, Stale=128, Grown=42, Expired=0, Unowned=0; 72 worker входят в New. Квалифицировано дерево `d398dc284d85722bc3ffafa5eaafdacf88eaf8c4`; отчётные файлы добавлены после исполнения. [8](#p0-next-source-8)
- **Scheduler / #660, сохранённый `203c7bacef98c0445549512a2b6cab61eca6dcd1`.** Обе upgrade-ветви сохраняют снимок до мутации, первоначальную и восстановительную ошибки; create-only восстановление отклоняет занятое имя. Weekly-refresh сохраняет неопределённый исход ошибочного Create и не выполняет принудительную замену в компенсации. Прежние адресные результаты и сырые отрицательные контроли сохранены. [5](#p0-next-source-5)
- **Результат weekly schedule / #660, `026928c31977788444f6b3e3504324ae21106446`.** Подтверждённая пара настроек и задачи получает существующий applied-признак при отказе освобождения блокировки. Настоящий маршрут GUI → API сообщает `updated:true` и предупреждение; неприменённые и восстановленные изменения этим признаком не помечаются. API: 14 конечных сценариев PASS; маршрут: 6 PASS. Смежная выборка: 36 именованных PASS плюс пакет; полные build/vet — код 0. Все тестовые команды без SKIP; неуспешные промежуточные фазы, ошибочная первая XML-фикстура и её исправленная контрольная пара сохранены. [7](#p0-next-source-7)
- **Анализ порядка weekly-блокировок / #660.** Происхождение локального замыкания и точных nil/callback-контекстов расширено без общего исключения. Проходят 68 конечных фикстур, но производственный барьер остаётся FAIL на `errnoIs → Unwrap`. Неизвестная динамическая граница не признана безопасной. [7](#p0-next-source-7)
- **Serena/Product.** Прежние 74 пути и пять согласований сохранены; добавлены 35 точных входов #664/#665/#666. Итог: 109 дельт, 3323 файла, 50 823 826 байт, дерево `8928e54342bc700b07f977a1d8f22bbaf986ad04`. Действительный локальный коммит Source — `4c3eb47d002ea729fe80370a75506a1d0c9650ac`, родитель — master `75dbc6406123e22468f168b861d5e0622c9d5769`. Штатный `PreparePublisherSource` выдал снимок с SHA-256 `2bcb3c313dea40ddcb93c5e2d7cd06f69fc23ca98f0ee7fcc08186bff5b6c2a2`, `source_epoch=4e07a48c4d77d0cdd086dcda1f704cae8d2ccab8067a65811f414ea6de55482d` и `dirty_selected_source=false`; отдельное обратное чтение совпало. Исходники и 121 вход до/после неизменны. Это успешная подготовка Source, без выпуска Product, запуска Serena или полных тестов. Все три попытки сохранены, включая неверный путь Git template и тайм-аут первой записи Git-объектов. [9](#p0-next-source-9)
- **#655, `1a5a7dd04fe732df5c539860dde813c8c703586d`.** Сохранены адресные результаты wrapper/finalizer: операционная ошибка отделена от получения завершения, bind-refusal после полученного shutdown/stop/close возвращает код 3. Эти прежние проверки не устанавливают жизненный цикл установленного Serena и не переносятся на новый состав. [3](#p0-next-source-3)

Scheduler исполнялся на 3309 физических файлах базы `858812988833a84368c60fba1540ae601155fa71` с полным перечнем замен и точными тестовыми overlays. Финальный квалификационный перечень содержит 30 владельцев блокировок; самостоятельный #660 — 28. Это разные составы. Архитектурный участок проверен отдельно на точной базе #663 с четырьмя изменениями. Состав Serena исключает новые A1/A2 #660 и все изменения #663. Ни один из этих результатов не является общей квалификацией всех текущих голов.

<a id="p0-next-a-20261122"></a>
#### A. Закончить обязательные производственные контракты

**Архитектура — #663.** Следующий участок выбирать по текущему полному скану с 2656 нарушениями и действительным владельцам зависимости. В `GUIOwnerLifecycle` остаётся совместимое создание `api.NewAPI()` при отсутствии явно переданной политики: дальнейшая передача должна идти от реальной точки сборки, сохранять создание владельца до `Server`, порядок политики, settings-блокировки и публикации. Новый preferences-контракт не меняет это ограничение. Независимость подставных зависимостей двух серверов не означает независимые физические хранилища настроек. Общий барьер требует предметных исправлений; повышать пределы и удалять остальные Stale оптом нельзя. Для worker сначала установить имеющиеся отмену, закрытие и получение завершения.

**Weekly: закончить доказательство порядка блокировок.** Реальный отказ теперь находится в `secure_create_client_config_windows.go:315`: вызов `Unwrap()` через локальный интерфейс не имеет доказанного тела. Следующий срез должен установить происхождение ошибки для конкретного вызова, включая назначения, параметры/возвраты, `%w`, подменяемые обработчики и следующую ошибку после Unwrap. Сохранить рёбра к возможным локальным и импортированным проектным методам; неизвестные происхождения, смешанные контексты и превышение бюджета должны завершать анализ отказом. Перечень локальных реализаций или исключение по имени `Unwrap` не замыкают множество динамических целей. После исправления исполнить отрицательные фикстуры скрытой settings-блокировки и сам производственный барьер; одних положительных фикстур недостаточно. [7](#p0-next-source-7)

**Scheduler и weekly: владение поколением перед удалением.** Исправленные upgrade/recovery и applied-классификация сохранены. Create-only восстановление защищает занятое имя от замены, но предшествующий `DeleteTask` работает по имени. Снимок, равенство XML, кооперативная блокировка и удержанный COM-объект не доказывают владение поколением после последнего наблюдения. Следующий самостоятельный контракт должен либо обеспечивать исключительное право записи для соответствующего пространства задач, либо отказывать в разрушительной замене при отсутствии такого права. Условие должно покрывать настоящих потребителей стабильного имени. Общий `ImportXML` с `/F` у других потребителей не объявлен устранённым. Нативные внешняя замена, идентичный XML другого поколения и неопределённый результат действия остаются отдельными сценариями. [7](#p0-next-source-7)

**Serena/Product: перейти от Source к отдельным образам и потребителям.** Использовать точные состав, действительный коммит, штатную квитанцию подготовки и снимок из [9](#p0-next-source-9), учитывая её фактический статус. Исторические 37/74 пути и рассчитанное дерево не выдавать за эту новую подготовку. Затем нужны отдельные допустимые ordinary Product, publisher с ролью `serena-qualification` и командный тестовый Product #657 с ролью `product` и тестовым назначением. Последний имеет пустой `source_epoch`; `SourceSnapshotPath` запрещён вместе с `TestStateIsolatedProduct`. Получение Source не является выпуском ни одного из этих образов. Прежние проверки состава файлов и PowerShell 5.1 не заменяют выпуск и установку. Рабочую схему V1 сохранить; экспериментальные V2/V4 не объявлять действующей реализацией.

Чтение исходников, подготовка регрессий и изолированные проверки с подставными зависимостями продолжаются на уже допущенных инструментах и имеющихся кэшах. Установочные испытания, настоящий Product/Serena, native Scheduler Run/RunOwned/Stop/Delete, изменение прав и внешний конкурент требуют отдельно допущенного окружения. Этот предел относится к соответствующему запуску, а не ко всей независимой работе с кодом.

**Ближайший проход:** происхождение ошибок у динамического `Unwrap` и безопасный контракт удаления поколения Scheduler; затем отдельные Product/publisher-входы для подготовленной Serena-композиции и допуск полных тестовых наборов.

<a id="p0-next-b-20261122"></a>
#### B. Квалифицировать согласованную композицию сквозным исполнением

После устранения относящихся к сценарию блокеров закрепить одну точную композицию, принятые TestMain/helper-входы и реальные зависимости CMake, Hyperfine, oneAPI, Product и Serena. Затем исполнить обязательные наборы §4 с сохранением JSON-событий:

```text
go test -count=1 -timeout 5m -json ./...
go test -tags=test_state_path_env -count=1 -timeout 5m -json ./internal/api/ ./internal/cli/
```

Полный запуск до проверки изоляции всего состава не допущен. Для каждого FAIL/SKIP указывать конкретную причину и последствие; объяснённый NOT_RUN остаётся работой. Тесты перемещённого `mcproute` исполнять отдельно: импорт пакета их не запускает. Build/vet и адресные выборки не заменяют стандартные и тегированные полные наборы.

**Отдельный найденный дефект:** `(*secretsInitRecoveryOwner).locked`, `internal/api/secrets_init_recovery.go:535`, отбрасывает ошибку `Unlock` в defer. При успешном `fn` вызывающий получает успех даже после неподтверждённого освобождения. Исправление должно принадлежать этому владельцу, сохранять первоначальную и release-причины и согласовать реестр неподтверждённого освобождения. Его добавление в перечень конструкторов A2 не исправляет и не квалифицирует release-контракт. Нужны различающие случаи успешной операции, первоначального отказа и совмещённого отказа освобождения. [7](#p0-next-source-7)

На отдельно допущенных системных входах проверить установку, обновление, отмену и восстановление Serena/Product: исходное поколение процесса, готовность, исходный endpoint, журнал и настоящих journal/backend/abort-потребителей. Подтвердить остановку исходного дочернего процесса и завершение необходимого дерева в общем сроке. При подготовке Source непосредственно наблюдалась граница старой внешней обёртки: после её 60-секундного тайм-аута дочерний Git продолжил импорт, журнал вырос, а процессы позже завершились самостоятельно. Исходная квитанция FAILED и признак `process_tree_unresolved` сохранены; поздний полный вывод и его исходный префикс разведены. Последующий успешный запуск с обоснованным сроком 300 секунд не закрывает контракт общей остановки дерева. Отдельно проверить route и сохранение регистрации при автоматическом prune.

Исполнить поддерживаемые платформы, включая POSIX Go reader #668 и Unix ARM64. Компиляция без исполнения не закрывает платформу. Test-only enrollment не считать продуктовым путём; успех композиции не переносить на каждую самостоятельную голову PR.

**Условие завершения:** все обязательные сценарии подтверждены на допустимом точном источнике; необъяснённых FAIL/SKIP нет; обязательного NOT_RUN не осталось.

<a id="p0-next-c-20261122"></a>
#### C. Получить недостающие измерения и обоснование Rust

Для Relay #629/#626 и CMake #624 сохранить законченные функциональные исправления. Измерить настоящих потребителей на одинаковых входах: пиковую и удерживаемую память, предел параллельности, распределения задержек, отмену и потери. Прежние 32/32 сообщения GET-SSE подтверждают один функциональный сценарий. SSE — Server-Sent Events, серверные события; возобновление потока, начатого POST, остаётся нереализованным. Повтор операции с неизвестным эффектом не использовать вместо восстановления.

Для Rust #625 → #644 → #631 выбрать действительного Go-потребителя, проверить межъязыковую границу и действующие контракты владения процессом/Product. Необходимы измеримая польза либо отдельное продуктовое требование. Недоступность конкретного `a217c7799a0214967bf86211542e508162c680b5` для исходной нативной области снята: с Wave прочитаны его commit и 64 неизменяемых Rust/Cargo/C-header/Go-bridge/test blob, всего 649751 байт; все идентификаторы и исторические SHA-256 совпали. Живая ветка уже указывает на `31de3217b9b25492a23c288160936a6e571bc4ba`; её чистота и применимость к a217 не заявляются. Остальные 51 документ/свидетельство поддерева этим сбором не получены. Новых Rust/Go/DLL запусков и испытаний не было. [10](#p0-next-source-10) Библиографию #644 сохранить при разрешении документального конфликта.

**Reader #627, точный `6615d239fe066eaa5fa78c22a5272d6602528274`.** Получены и проверены все десять файлов PR, прочитаны полный Rust-crate и 16 текущих тестовых корней. Нового доказанного дефекта просмотренного алгоритма не установлено. Открыты настоящий отказ чтения метаданных открытого файла, ошибки закрытия root/intermediate/final и первоначальная ошибка вместе с cleanup; имеющиеся native read failure и счётчик handles эти ветви не покрывают. Минимальный следующий срез — конкретные проверки передачи исходов у существующего Rust-владельца; подставные коды не закрывают нативные отказы. [10](#p0-next-source-10)

В #627 нет C-совместимого экспорта и Go-адаптера. Перед его разработкой согласовать ограничение Rust 1 МиБ и обязательный digest с настоящими Go-потребителями: backup требует 16 МиБ и допускает пустой digest при захвате; также нельзя терять context/cause, компонент ошибки и строгий признак чистого отсутствия. Результаты Go reader #668 на Rust не распространяются. [10](#p0-next-source-10)

<a id="p0-next-d-20261122"></a>
#### D. Завершить аудит очереди и публикаций

Наблюдение 22 ноября 2026 года, 21:31:46–21:34:49 UTC: открыты 30 PR, все Draft; фактический master дважды прочитан как `75dbc6406123e22468f168b861d5e0622c9d5769`. Снимок сделан после новых #660/#663 и до документального обновления #664; он ещё содержит #664 `8fc6780873e8d2580ea889c572535c5fb8a430dd` и не подменяет последующее обратное чтение. Внешнее ревью должно относиться к точным новым головам: #660 `026928c31977788444f6b3e3504324ae21106446`, #663 `67f89401c31736399c84d866828241db8c12d8cb`, новой публикации #664 и #655 `1a5a7dd04fe732df5c539860dde813c8c703586d`. Прежний отзыв #660 относится к `1b870e04f58bbf60fde2d2339fcd4ae9b50b24c3`, отзыв #655 — к `2defe618259f7db4144824d19927b032300d160d`. Они не покрывают новые изменения. Собственное и независимое внутреннее ревью сохраняются отдельно. [11](#p0-next-source-11)

Внешний платный/квотный исполнитель и ручной CI, то есть непрерывная интеграция, требуют отдельного допуска; отсутствие результата остаётся REVIEW_PENDING. После предметных правок сверить затронутые зависимости, конфликты и актуальность свидетельств. Промежуточное значение GitHub mergeable не заменяет свежую проверку; оно не устанавливает готовность или право слияния.

Закрывать донорские PR только после подтверждения сохранности всего уникального кода, тестов и свидетельств у существующего владельца и обратного чтения публикации. Новые адресные исправления и source-композиция не доказывают поглощение #643/#650/#654/#655/#657/#660/#663. Не создавать дублирующих PR и не объединять независимые обязанности ради уменьшения числа ветвей. Слияния, force push и удаление ветвей не выполняются.

После подтверждения публикаций переносить непосредственно в trash лишь подтверждённо ненужные неактивные копии. Единственные результаты, материалы восстановления и активный Source с его export/snapshot сохранять вне trash; сомнительные каталоги не перемещать. Удалённая работа остаётся в `wave-work`; trash автоматически не очищается. Финальный критерий — самостоятельные полезные PR с выполненными условиями готовности.

<a id="p0-next-sources-20261122"></a>
#### Источники этой контрольной точки

1. <a id="p0-next-source-1"></a>[#663: сохранённые LSP-владелец и исторический скан](https://github.com/applicate2628/mcp-local-hub/blob/c7617d1027888271a83c3b724171e1363289995e/docs/modernization/verification/lsp-router-owner-20261122/README.md).
2. <a id="p0-next-source-2"></a>[#660: допуск snapshot и прежний состав](https://github.com/applicate2628/mcp-local-hub/blob/63ba3e771cb5a165e276bf7c481e10a3d3a19837/docs/modernization/verification/scheduler-upgrade-snapshot-20261122/README.md).
3. <a id="p0-next-source-3"></a>[#655: приём завершения wrapper и пределы доказательства](https://github.com/applicate2628/mcp-local-hub/blob/1a5a7dd04fe732df5c539860dde813c8c703586d/docs/modernization/verification/serena-wrapper-receipt-20261122/README.md).
4. <a id="p0-next-source-4"></a>[#663: GUIOwnerLifecycle и сохранённое исполнение](https://github.com/applicate2628/mcp-local-hub/blob/65fea0b567a80f8793ccd417e9503c674e340f72/docs/modernization/verification/gui-owner-policy-20261122/README.md).
5. <a id="p0-next-source-5"></a>[#660: upgrade/weekly recovery и точные события](https://github.com/applicate2628/mcp-local-hub/blob/203c7bacef98c0445549512a2b6cab61eca6dcd1/docs/modernization/verification/scheduler-upgrade-recovery-20261122/README.md).
6. <a id="p0-next-source-6"></a>[Исторические 37/74 входа Serena/Product](../../docs/modernization/verification/serena-product-composition-20261122/README.md).
7. <a id="p0-next-source-7"></a>[#660: applied-результат, raw-аудит, Unwrap и поколение Scheduler](https://github.com/applicate2628/mcp-local-hub/blob/026928c31977788444f6b3e3504324ae21106446/docs/modernization/verification/weekly-result-owner-20261122/README.md).
8. <a id="p0-next-source-8"></a>[#663: preferences-владелец, четыре нарушения и общий FAILED](https://github.com/applicate2628/mcp-local-hub/blob/67f89401c31736399c84d866828241db8c12d8cb/docs/modernization/verification/client-prefs-owner-20261122/README.md).
9. <a id="p0-next-source-9"></a>[109 входов Serena, подготовка Source и все фактические попытки](../../docs/modernization/verification/serena-source-preparation-20261122/README.md).
10. <a id="p0-next-source-10"></a>[Rust reader, действительные Go-контракты и получение a217](../../docs/modernization/verification/residual-next-closeout-20261122/C-source-triage/README.md).
11. <a id="p0-next-source-11"></a>[Очередь, точные ревью и обратное чтение публикаций](../../docs/modernization/verification/residual-next-closeout-20261122/README.md).


## 7. Ссылки и обозначения

1. [Прежний план `cf5a3b11`][history] — вся история и исходные ссылки.
2. [R22/R23, `b1d932ea`][r22] — архивы/квитанции, `audit/go-budget/README.md`, `audit/go-inventory/RESULTS.md`.
3. [Go recovery, `09565554`][recovery] — квалифицированные входы и последние общие FAIL.
4. [Итоговый аудит R24 в #623][r24] — текущая публикация, архивы и сверка очереди.
5. [Правила][rules] и [приёмка][runbook] — обязательные критерии; слияние агентом запрещено.
6. [R25, `a4c6de78`][r25] — 70 опубликованных файлов: [аудит][r25-audit], CMake, reader, источники Rust и выбранные Go-проверки.
7. [Reader #627: реальный отказ `ReadFile`][reader-followup] — отдельное продолжение; Git blob тестового файла `d16433d1db44f873e570d4cd65e2ac6f749ebc55`, SHA-256 `f77765527f80c93677d2ec3cb6991a2fa64c446b50c9c4f563136443603aa6b4`. Первоначальный отказ форматирования и окончательный успешный результат сохранены.
8. [Prune recovery #660, `1cffaab021686a7ae27a5ffc038f280160f96a60`][prune-recovery] — адресное продолжение: точная база с четырьмя подменами, отрицательный контроль, кандидат, сохранённый FAILED соседней выборки и открытые условия.

**Дополнения этого продолжения:** GUI — графический интерфейс; ASCII — базовая семибитная таблица символов; BOM — метка порядка байтов в начале текстового файла. Baseline — закреплённый список архитектурных исключений; New/Stale/Grown — новые нарушения, исчезнувшие исключения и рост прежних метрик. Scheduler — планировщик заданий; stop intent — сохранённое намерение держать службу остановленной. Отрицательный контроль — проверка исходного дефектного варианта тем же различающим сценарием.

**Термины:** PR — запрос на включение изменений; Draft — черновик; HEAD — вершина ветки; SHA-256 — контрольная сумма; blob/tree — содержимое файла/дерева Git. PASS/FAIL/SKIP/NOT_RUN — успех/отказ/пропуск/не запускалось; UNKNOWN — не установлено. Overlay — перечисленная подмена файлов на точной базе. CI — непрерывная интеграция; API/CLI — программный интерфейс/командная строка; FFI — межъязыковой интерфейс; debug/`-race` — отладочная сборка/детектор гонок. PID/SID — идентификатор процесса/безопасности Windows; CIM/COM — управленческая/компонентная модели; XML — формат определения задачи. CST — CST Studio Suite; LSP — протокол языкового сервера; SSE — серверные события; TCP — транспортный протокол; UV — менеджер Python-сред. Product — комплект исполняемых файлов. R09–R25/WP-11E — прежние идентификаторы работ, их содержание в истории.

[history]: https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md
[r22]: https://github.com/applicate2628/mcp-local-hub/blob/b1d932ea8925ef3324d539e5de006daeae65ba2a/docs/modernization/verification/completion-r22-r23-2026-11-21/README.md
[recovery]: https://github.com/applicate2628/mcp-local-hub/blob/0956555462d356bd29a08af1b6df861a4fa10b0a/docs/modernization/verification/go-recovery-qualified-inputs-2026-11-20/RESULTS.md
[r24]: https://github.com/applicate2628/mcp-local-hub/blob/cf7d713522d5b99d4fafab8f274d420ab13f95b9/docs/modernization/verification/completion-r24-2026-11-21/README.md
[r25]: https://github.com/applicate2628/mcp-local-hub/blob/a4c6de78d867d9e99ee596c15251ac7d4a522737/docs/modernization/verification/completion-r25-2026-11-21/README.md
[r25-audit]: https://github.com/applicate2628/mcp-local-hub/blob/a4c6de78d867d9e99ee596c15251ac7d4a522737/docs/modernization/verification/completion-r25-2026-11-21/AUDIT.md
[reader-followup]: https://github.com/applicate2628/mcp-local-hub/blob/3d5bcdbffec44efe3ea862815bd58666b7f62c5b/docs/modernization/verification/reader-native-read-2026-11-21/README.md
[prune-recovery]: https://github.com/applicate2628/mcp-local-hub/blob/1cffaab021686a7ae27a5ffc038f280160f96a60/docs/modernization/verification/prune-recovery-2026-11-21/README.md
[rules]: ../../AGENTS.md
[runbook]: ../../docs/agent-runbook.md#pr-review--merge-workflow-mandatory

## 8. Адресная диагностика тайм-аутов и зависимостей, 17.11.2026

[Диагностика 17 ноября в неизменяемой истории](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#8-адресная-диагностика-тайм-аутов-и-зависимостей-17112026). Текущие задачи — §§1–6.

### Индекс 34 сохранённых HTML-якорей

H01–H34 — указатели на исходные разделы фиксированной истории, не новые этапы разработки.

<a id="go-gates-20261117"></a>
H01. [Go gates](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#go-gates-20261117).

<a id="go-testshards-20261118"></a>
H02. [Go shards](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#go-testshards-20261118).

<a id="platform-preflight-20261118"></a>
H03. [Платформы](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#platform-preflight-20261118).

<a id="measurements-review-20261118"></a>
H04. [Измерения/reader](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#measurements-review-20261118).

<a id="serena-clean-source-20261118"></a>
H05. [Serena: исходник](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#serena-clean-source-20261118).

<a id="serena-cleanup-review-20261118"></a>
H06. [Serena: cleanup](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#serena-cleanup-review-20261118).

<a id="serena-independent-review-20261118"></a>
H07. [Serena: ревью](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#serena-independent-review-20261118).

<a id="relay-uv-product-review-20261118"></a>
H08. [Relay/UV/Product](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#relay-uv-product-review-20261118).

<a id="remaining-after-relay-20261118"></a>
H09. [Остаток Relay](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#remaining-after-relay-20261118).

<a id="rust-measurement-product-review-20261118"></a>
H10. [Rust/измерения](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#rust-measurement-product-review-20261118).

<a id="remaining-after-rust-review-20261118"></a>
H11. [Остаток Rust](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#remaining-after-rust-review-20261118).

<a id="consumer-maps-20261118"></a>
H12. [Потребители](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#consumer-maps-20261118).

<a id="remaining-after-consumers-20261118"></a>
H13. [Остаток карт](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#remaining-after-consumers-20261118).

<a id="r16-port-observation-20261118"></a>
H14. [R16: PID](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#r16-port-observation-20261118).

<a id="remaining-after-r16-port-observation-20261118"></a>
H15. [Остаток PID](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#remaining-after-r16-port-observation-20261118).

<a id="r16-status-observation-20261119"></a>
H16. [R16: status](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#r16-status-observation-20261119).

<a id="remaining-after-r16-status-observation-20261119"></a>
H17. [Остаток status](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#remaining-after-r16-status-observation-20261119).

<a id="r17-contracts-20261119"></a>
H18. [R17: контракты](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#r17-contracts-20261119).

<a id="remaining-after-r17-contracts-20261119"></a>
H19. [Остаток R17](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#remaining-after-r17-contracts-20261119).

<a id="r17-hidden-task-20261119"></a>
H20. [Hidden task](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#r17-hidden-task-20261119).

<a id="remaining-after-r17-hidden-task-20261119"></a>
H21. [Остаток hidden](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#remaining-after-r17-hidden-task-20261119).

<a id="r17-export-native-20261119"></a>
H22. [Нативный экспорт](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#r17-export-native-20261119).

<a id="public-go-read-checkpoint-20261119"></a>
H23. [Go: чтения](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#public-go-read-checkpoint-20261119).

<a id="r17-last-result-20261120"></a>
H24. [LastResult](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#r17-last-result-20261120).

<a id="native-last-result-and-cmd-env-20261120"></a>
H25. [LastResult/CMD](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#native-last-result-and-cmd-env-20261120).

<a id="go-state-isolation-and-negative-last-result-20261120"></a>
H26. [Изоляция/LastResult](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#go-state-isolation-and-negative-last-result-20261120).

<a id="go-recovery-qualified-inputs-20261120"></a>
H27. [Go recovery](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#go-recovery-qualified-inputs-20261120).

<a id="scheduler-create-cim-inputobject-20261120"></a>
H28. [Create/CIM](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#scheduler-create-cim-inputobject-20261120).

<a id="scheduler-prune-resolver-20261120"></a>
H29. [Prune/resolver](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#scheduler-prune-resolver-20261120).

<a id="scheduler-cancellation-20261120"></a>
H30. [Отмена/CLI](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#scheduler-cancellation-20261120).

<a id="install-snapshot-guard-20261121"></a>
H31. [Допуск замены](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#install-snapshot-guard-20261121).

<a id="current-task-recovery-20261121"></a>
H32. [Восстановление](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#current-task-recovery-20261121).

<a id="r22-r23-completion-20261121"></a>
H33. [R22/R23](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#r22-r23-completion-20261121).

<a id="remaining-after-r17-export-20261119"></a>
H34. [Остаток до R24](https://github.com/applicate2628/mcp-local-hub/blob/cf5a3b11eab69e968ae1efeeaf2016b5a7a990b6/.plans/2026-11/open-pr-integration-20261117.md#remaining-after-r17-export-20261119).




[audit-current]: https://github.com/applicate2628/mcp-local-hub/blob/cc7b33a9e69028165cbab7042c536f846e6f901f/docs/modernization/verification/pr-state-audit-2026-11-21/README.md

[gui-owner]: ../../docs/modernization/verification/gui-original-owner-2026-11-22/README.md

[cmake-terminal]: https://github.com/applicate2628/mcp-local-hub/blob/5ee707f388dbcdd448d910ab7c2c65b4cdad0424/docs/modernization/verification/cmaketrace-terminal-cancellation-2026-11-22/README.md

[perftools-probe]: https://github.com/applicate2628/mcp-local-hub/blob/1eb934595d3c21954d0bddb934be57a3fe3138cf/docs/modernization/verification/perftools-version-probe-2026-11-22/README.md
[relay-response]: https://github.com/applicate2628/mcp-local-hub/blob/f11cd6cf1f4031f3a2d7db60fb5d4edf19d0a4da/docs/modernization/verification/relay-response-qualification-20261122/README.md
[scheduler-hold]: https://github.com/applicate2628/mcp-local-hub/blob/0bdb725ed261c532eba07d645c2a14880d12b9fd/docs/modernization/verification/scheduler-hold-composition-20261122/README.md


[go-reader-close]: https://github.com/applicate2628/mcp-local-hub/blob/1b7655ae9a0dec7d6821d8419087fd92ccadbb62/docs/modernization/verification/go-reader-close-errors-20261122/README.md
[relay-session-retry]: https://github.com/applicate2628/mcp-local-hub/blob/4b6ec39930cb5a0498dba068b99dbf29ba7129b7/docs/modernization/verification/relay-session-retry-20261122/README.md


[manifest-services]: https://github.com/applicate2628/mcp-local-hub/blob/d39b99db427eee026af12f8120c24477a2d9612a/docs/modernization/verification/manifest-services-2026-11-22/README.md
[scheduler-stop-errors]: https://github.com/applicate2628/mcp-local-hub/blob/b575b2c1c44c03bd14da281f8b81f50c6aec4bb9/docs/modernization/verification/scheduler-stop-errors-20261122/README.md
[product-inventory]: https://github.com/applicate2628/mcp-local-hub/blob/477f6e3f66eca482e2267351af3535c62db8ebb2/docs/modernization/verification/product-inventory-20261122/README.md
[product-parser]: https://github.com/applicate2628/mcp-local-hub/blob/f20bc4ae5a369e7c0be0f7ad4a0f0ba9ea758a57/docs/modernization/verification/product-powershell51-parser-20261122/README.md

[lsp-router-owner]: https://github.com/applicate2628/mcp-local-hub/blob/c7617d1027888271a83c3b724171e1363289995e/docs/modernization/verification/lsp-router-owner-20261122/README.md
[scheduler-upgrade-snapshot]: https://github.com/applicate2628/mcp-local-hub/blob/63ba3e771cb5a165e276bf7c481e10a3d3a19837/docs/modernization/verification/scheduler-upgrade-snapshot-20261122/README.md
[serena-wrapper-receipt]: https://github.com/applicate2628/mcp-local-hub/blob/1a5a7dd04fe732df5c539860dde813c8c703586d/docs/modernization/verification/serena-wrapper-receipt-20261122/README.md

</details>
