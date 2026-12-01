# Повторный аудит плана B — 1 декабря 2026

> **Область замечаний:** исходный план `271347ed`. Их решения внесены в [текущий единый план](../../../../.plans/2026-11/open-pr-integration-20261117.md); итог и проверка правки — в [общем отчёте](README.md). Предложения ниже не образуют второй самостоятельной очереди.

## Содержание

1. [Область и границы](#область-и-границы)
2. [Приоритетные исправления](#приоритетные-исправления)
3. [Предлагаемый текущий маршрут B](#предлагаемый-текущий-маршрут-b)
4. [Именованный обязательный набор](#именованный-обязательный-набор)
5. [Что не изменять и не возвращать в очередь](#что-не-изменять-и-не-возвращать-в-очередь)
6. [Источники](#источники)


## Область и границы

Повторно прочитаны текущий раздел канонического плана на #664 `271347ed7a336b2a9b42e8b99657591beb503a83`, опубликованный pipeline audit, сохранённые Producer19 и Runtime13 DATA receipts, исторический runtime7 driver/receiver и соответствующие исходники API/CLI. Свежая GitHub-проверка: #665 `a68238635c26522a0ae0aa65e2489d9ceac05a8a`, #666 `15bd59a7cd2f0a5a4495215eb8f5dcf3c20a54d4`, #667 `312c3e7a0237a589cbafb896732fd6be4130d4d2`; все открыты Draft, у трёх base `f78059f582ea0bef8f2b1cd2adc89c18ff0cac82`. #664 head неизменен. Wave недоступен; новый код Runtime13, который присутствует только на Wave, заново не прочитан. Никаких native/build/test/WSB/публикационных запусков не выполнено.

Это аудит точности плана и границ уже готовых результатов, не новый Product PASS. Исторический runtime7 ниже — первичный источник ранее согласованного контракта и конкретных бюджетов, не доказательство того, что непрочитанный Runtime13 сохраняет каждый предикат.

## Приоритетные исправления

### P-B01 — выполненная привязка Runtime13 снова стоит следующим действием

**Подтверждённая ошибка плана.** Канонический план, таблица 4 / этап 1, строка 93: «привязать существующий Runtime13 request/driver к принятому receipt». Таблицы 2 и 6 того же плана уже признают Request85 → inputs86 → Bound87 CLOSED и `BOUND_NOT_EXECUTED`. Сопроводительный pipeline audit, строки 145, 166, 180, также повторяет старый `bind` next step. Его строка 34 требует создать текущий блок плана, который уже создан.

**Прямое доказательство:** `runtime13_data_receiving_audit.json` содержит source `1553fef5f448eb6ed3df92395f9f040339e985ca`, tree `35f32284d143c508bcf2eb132bb9705286f68c46`, 4893 source files; metadata15/runtime-input3004 pins; четыре Bound DATA файла, 557067 B; исходные три host/guest exit 0, wait/join/dispose. Root повторно сверил четыре файла и связь request → binding → Producer19.

**Исправление:** этап 1 завершён в этой области. Следующий шаг — получить доступ к существующему guest и сверить актуальность нужных входов, принять review точных шаблонов, затем prepare/Prepared receiving, delivery/Delivered receiving и full. Request85, bind86 и export87 повторять не требуется. Старый pipeline report заморозить с датированной пометкой «оперативные TODO ниже заменены текущим разделом», не переписывать исходные исторические факты.

### P-B02 — запрет повторов смешивает Producer build с обязательным `go build`

**Смысловая неоднозначность с риском ослабления либо лишних запусков.** Канонический план, строка 140, запрещает «Producer/build/DATA receiving … и принятый CST», а строки 106–107 одновременно сохраняют обязательные полные команды. Первый literal содержит `go build ./...`; default `go test ./...` естественно включает Windows CST root. Убрать их из literal ради запрета повторов нельзя.

**Исправление:** «Не повторять отдельную Producer19 Product-сборку, завершённый DATA-приём и дополнительный адресный CST на тех же входах. Обязательный `go build ./...` остаётся в literal gate, CST остаётся в естественном inventory `go test ./...`; этот запуск не считается отдельной повторной задачей». 717 исторических CLI-сценариев не восстанавливать заново. Чужой/full другого source PASS не переносить на Source20.

### P-B03 — до full нужен явный выбор Source20 либо составного исходника

**Плановая недоопределённость, не установленный дефект продукта.** B2 `b44453d4…` — сестринский six-file delta после db5a, а Runtime13 уже связан с точным `1553fef5…`. Таблица 6 требует сохранить уникальный B2 delta и затем один full на «выбранном актуальном source», но не задаёт проверяемого решения, какая композиция выбрана. Указание «не пересобирать Producer» нельзя переносить на изменившиеся значимые входы.

**Исправление — короткая развилка до затратного full:**

1. Сопоставить существующие B2 pre/postimages с `1553fef5`, определить полезную уникальную cleanup-policy/test дельту и её владельца. Не писать её заново.
2. Если принимается неизменный `1553fef5`, продолжить уже связанный Runtime13, B2 оставить отдельной scoped задачей; B2 исторический loader/Producer FAIL не блокирует B1.
3. Если B2 либо иная поправка обязательно входит в принимаемый source, зафиксировать новый exact-source набор и новую привязку. Переиспользовать только совместимые unchanged outputs; изменившиеся compiled inputs собрать заново по их владельцу. Старый Producer19 по определению не доказывает binary другого исходника. Не выполнять полные B1 и B2 параллельно «на всякий случай».

Это не запрет публиковать готовый scoped B1 отдельно и не перенос всего портфеля в один огромный PR. Решение должно иметь исходник, область, owner и явный статус B2, а не только слово «selected».

### P-B04 — размер общего бюджета нельзя выводить из package timeout

**Неточная формулировка плана.** Строка 110: «`5m` — timeout Go package, не повод ослабить gate увеличением outer deadline». Прочитанный первичный driver прямо различает бюджеты:

**Таблица 1. Раздельные бюджеты исторического конвейера.**

| Уровень исторического runtime7 | Точная реализация |
|---|---|
| Go package | literal `-timeout 5m`, `driver_successor.py:45–46` |
| Последовательность пакетов | `GOFLAGS` включает `-p=1`, строки 74–83 |
| build и vet | каждый `timeout=900` секунд, строки 495–499 |
| default whole command | `timeout=max(900, 360*len(package_manifests["default"]))`, строки 500–508 |
| tagged whole command | `timeout=900` секунд, строки 511–517 |
| Original native owner | receiver проверяет 305 секунд work (5 bootstrap + 300 test), затем 10 cleanup, строки 204–224 |
| Original request/replay | receiver проверяет 355 секунд и `qualification_deadlines_extended is False`, строки 510–527 |

**Исправление:** «`5m` сохраняется для каждого Go package. Бюджет whole phase/outer заранее согласуется с package inventory, служебными этапами и закрытием; он не равен 5 минутам. В exact Runtime13 проверить эти отдельные границы. Уже начавшиеся original work/cleanup/replay deadlines не продлевать, прежний FAIL не переименовывать в PASS после изменения бюджета». Нельзя объявлять Runtime13 исправленным по чтению runtime7; это конкретный пункт ещё предстоящего template review.

### P-B05 — закрытый B3 помещён в открытый остаток без открытого действия

**Плановая неоднозначность.** Строка 142 таблицы 6: «Accepted native C/local pipe scope переиспользуется; commercial solver/installed route/full B этим не закрыты». Здесь нет незавершённого B3-действия, только пределы принятого результата. Читатель может добавить новую коммерческую CST-квалификацию, которой исходный запрос об actual C/C++ compiler не требовал.

**Исправление:** B3 = `DONE_SCOPED` в таблице готового. Для нового выбранного source остаётся только установить применимость существенных source/toolchain inputs и принять CST в обязательном full inventory. Коммерческий solver и installed route — ограничения прежнего вывода; они становятся отдельной задачей только при независимом явном контракте/заявке, а не из-за самого отсутствия такого PASS.

### P-B06 — подготовка Runtime13 сжата до двух слов и не задаёт условия перехода

**Пробел воспроизводимости.** Строки 56/140 называют «review exact templates/driver, штатные prepare/delivery», но не различают принятую metadata-привязку, чтение payload, подготовленный runtime, доставленное запускаемое окружение и actual execution. Присутствие `reviewed=false` упомянуто корректно, однако границы prepare/delivery и идентичности двух новых manifest hashes не вынесены в текущую операционную очередь.

**Исправление:** добавить маленькую последовательность B-R0…B-R5 ниже. Это уточнение существующего маршрута, не новый framework и не новый обязательный тест. Historical template review `03800ce5…` можно переиспользовать только в указанной области source/ownership predicates и только для совпавших bytes. Манифест явно помечает unchanged roles `scope`, `primitives`, `launcher`; новый review концентрировать на `adapter/core/driver` и взаимодействии с удерживаемыми прежними владельцами. Не выставлять `reviewed=true` механически.

## Предлагаемый текущий маршрут B

**Область конкретных operands ниже:** таблица B-R0…B-R5 и приведённые hashes относятся к неизменному Source20 `1553fef5`. Если решение B-R1 требует новой композиции, используются её собственные фактически принятые source-bound request, inputs, binding, payload identities и S/M. Порядок приёма остаётся тем же; старые значения не подставляются в новую композицию.

**Таблица 2. Операции и условия перехода B.**

| ID | Статус | Действие / условие выхода |
|---|---|---|
| B-R0 | DONE | Source20 identity, Producer19 original closure и compiled DATA приняты; Runtime13 Request/inputs/Bound приняты. Не запускать эти операции заново |
| B-R1 | NEXT | Согласовать source composition по P-B03. Для неизменного Source20 проверить свежую доступность существующего guest/входов и exact template review. Accepted historical review переиспользовать в его пределах, candidate `reviewed=false` сохранить до фактического review |
| B-R2 | NOT_RUN | Создать reviewed manifest с фактическим новым SHA-256 `S`; выполнить существующий prepare с inputs SHA `6be98315…` и `S`. Получить исходное CLOSED/guest0 и пакет Prepared из 9 файлов; сверить actual payload/tool/template pins и новый runtime manifest SHA `M` |
| B-R3 | NOT_RUN | Существующий binder `delivery` получает exact request SHA `87c1a886…`, binding SHA `04dc6a1a…` и `M`; получить исходное CLOSED/guest0, пакет Delivered из 3 файлов и независимое receiving |
| B-R4 | NOT_RUN | Запустить уже существующий full launcher с `M`, две буквальные команды; полный package/root/event inventory, 44 выбранных наблюдения и обязательные additional roots. Реальные redirects stderr, native CST и original closure. При существующем совместимом полном результате сначала принять его |
| B-R5 | NOT_RUN | После positive full — wrong-checksum negative на том же принятом API image/namespace, один изменённый checksum, отказ конкретного admission без запрещённого child/effect, original closure. После этого source/code scope #666, evidence/plan #664 через штатные gates |

`S` и `M` ещё не существуют в принятых receipts. Это имена будущих фактических контрольных сумм, не значения для запуска. Prepare/delivery/full в этом аудите не выполнялись. Базовые неизменные входы:

**Таблица 3. Принятые идентификаторы неизменного Source20.**

| Вход | SHA-256 |
|---|---|
| Producer19 root receiving | `b8377deac6792f2218307a1327a27878be71f69195539ad8fa7e2cd3355a48b3` |
| Producer19 compiled inputs | `5bf9180774a6bf4924596fcab38e9a45954e913c3233ff4ece836edec7413020` |
| Runtime13 request | `87c1a886658348967079a68977f0ddfa8c4d63b77c5172791edb735663eac5aa` |
| Runtime13 binding | `04dc6a1a9cb8113f1efc3940ad40196c58644f2b6650bd51b91c6e217223282d` |
| Runtime13 inputs | `6be9831544a13ea2b276eb80686588c84efd70d2ed99c4cf66b521fe0c63c2a6` |
| Runtime13 candidate templates | `c2386561c071837aa6c73e2a502c513c2b80813a4eb1fdb2b7c0a55485638649` |

Current Bound flags: `product_or_helper_payloads_read=false`, `source_payloads_read=false`, `cache_payloads_read=false`, `native_commands_started=false`, `templates.reviewed=false`, `full_acceptance_executed=false`, `full_acceptance_pass=false`. Они ограничивают именно metadata-binding фазу и не отменяют предыдущий actual Producer19 output receiving.

## Именованный обязательный набор

Буквальные команды:

```text
go build ./... && go vet ./... && go test -count=1 -timeout 5m ./...
go test -tags=test_state_path_env -count=1 -timeout 5m ./internal/api/ ./internal/cli/
```

Каждая строка следующей таблицы должна дать один original `run` и один `pass` в default и tagged режиме: 22 × 2 = 44 выбранных наблюдения. Они не заменяют полный package inventory и closure. Набор получен из source runtime7, его сохранность требуется проверить в exact Runtime13 до запуска.

**Таблица 4. Двадцать два обязательных наблюдения на каждый режим.**

| № | Пакет | Точное имя |
|---:|---|---|
| 1 | internal/cli | `TestMigrateSerena_CatalogDynamicPool_RuntimeLegacyMissing_Proceeds` |
| 2 | internal/cli | `TestMigrateSerena_CallsInstallParsedManifest_NotDiskWrite` |
| 3 | internal/cli | `TestMigrateSerena_DrivesSupervisorRestart` |
| 4 | internal/cli | `TestMigrateSerena_NilSpecRowsHealedBeforeSpawn` |
| 5 | internal/cli | `TestMigrateSerena_LiveSupervisor_ReapClearsTheGateBeforeWrite` |
| 6 | internal/cli | `TestMigrateSerena_StartFailureAfterIntentCommit_DoesNotRollBackRegistry` |
| 7 | internal/cli | `TestMigrateSerena_PostCommitReconcileReadyTimeout_ExitsZeroWithWarning` |
| 8 | internal/cli | `TestMigrateSerena_PostCommitTimeoutSupervisorNotAlive_FailsLoud` |
| 9 | internal/cli | `TestMigrateSerena_NoRunningSupervisor_SkipsReap_WritesAndStarts` |
| 10 | internal/cli | `TestMigrateSerena_ConcurrentRegisterInWindow_AppearsInCommittedIntent` |
| 11 | internal/cli | `TestMigrateSerena_EmptyFirstSnapshot_WorkspaceRegisteredInWindow_RecomputesStart` |
| 12 | internal/cli | `TestMigrateSerena_AlreadyMigrated_RegistryDrift_RefansOut` |
| 13 | internal/cli | `TestMigrateSerena_EmptyFirstSnapshot_SupervisorRunning_LateReapClearsGate` |
| 14 | internal/cli | `TestMigrateSerena_Interlock_BlocksConcurrentSupervisorStartInWindow` |
| 15 | internal/cli | `TestCanonicalGUIRuntimeRecoveryNativeIndependentReplay` |
| 16 | internal/cli | `TestCanonicalSuccessorNativeControlRetainsOriginalFiles` |
| 17 | internal/api | `TestRotateSupervisorStderrSinkIfOversize_AtBoundary` |
| 18 | internal/api | `TestRotateSupervisorStderrSinkIfOversize_ReplacesExistingBackup` |
| 19 | internal/api | `TestSupervisorStderrSinkOversize_MatchesRotationThreshold` |
| 20 | internal/cli | `TestSupervisorStderrSink_CapturesRuntimePanic` |
| 21 | internal/cli | `TestSupervisorStderrSink_CapturesMainGoroutinePanic` |
| 22 | internal/cli | `TestSupervisorStderrSink_RecordsErrorExit` |

Первые десять строк следующей таблицы — дополнительные требования существующего receiver. Последняя строка — отдельно согласованный actual CST-контракт внутри Windows default inventory; её нельзя приписывать явному списку `mandatory()` только по наличию теста в пакете:

**Таблица 5. Дополнительные приёмочные границы.**

| Режим | Пакет | Имя / область |
|---|---|---|
| default | internal/process | `TestJob_BreakawayEnabledDescendantEscapesClose` |
| default | internal/process | `TestJobInformationTransportPreparationBoundary` |
| default | internal/process | `TestJobInformationTransportPreparationBoundary/real-native-typed-gc-and-creator` — обязательный child предыдущего root |
| default + tagged | internal/api | `TestSecretsInit_RecoveryNamespaceBoundary` |
| default + tagged | internal/api | `TestSecretsInit_RecoveryNamespaceRetainedDirectory` |
| default + tagged | internal/api | `TestSecretsInit_RecoveryNamespaceFailurePaths` |
| default + tagged | internal/api | `TestSupervisorPeerStrictControlConnections` |
| tagged | internal/api | `TestAttachExisting_PublicCLIReceiving` |
| default + tagged | internal/cli | `TestRunV5UpgradeWindows_UnreadableIntentAbortsUpgrade` |
| default + tagged | internal/cli | `TestWindowsProductPreflightOriginalEntrySet` |
| default на Windows | internal/daemon | `TestCstDirectFrontendCrossesGoCapabilityAndFixedLocalPipe` — actual native C frontend / local pipe; не commercial CST solver |

Обязательный root с SKIP не считается закрытым. Необязательные платформенные SKIP не следует механически переименовывать в дефекты; их применимость оценивается по объявленному контракту. В частности, `TestSupervisorStderrSink_RecordsErrorExit` без redirected stderr остаётся SKIP, даже если процесс/пакет exit0. Незавершённый либо дублированный event inventory и неполученное original closure исключают полный PASS при любых «44» в сводке.

## Что не изменять и не возвращать в очередь

- Producer19 12/12 commands, actual compiled output receiving и export28 закрыты; Runtime13 DATA binding закрыт. Повтор без изменённых входов не нужен.
- Исторические 717 CLI = 712 PASS + 5 SKIP в нескольких разных cohorts не являются одним full PASS и не требуют нового восстановления.
- Source20 Producer19 не отменяет B2 FAIL и не присваивает ему неизвестный original CreateProcess OS error. Диагностическое `0xC0070005` остаётся отдельным наблюдением.
- B2 объявленный `#Requires -Version 5.1` вопрос остаётся в совместимости: уже есть scoped source-review/UTF8-named-loader направление и 30/26 принятых контролей в continuation-v34. Не создавать новый framework и не повторять прежний ParseError. Сам будущий UTF8-loader успех также не докажет штатный `-File` контракт, если именно он объявлен supported.
- Historical Source13/template9315/preimage+patch/P2/late-reader вопросы остаются scoped UNKNOWN там, где originals не найдены. Канонический план уже корректно говорит, что они не образуют глобальный HOLD независимого current source; это правило сохранить.
- docs-only drift #664 не является изменением Product/source и не требует нового native прогонa. Нужны проверка delta и применимости, а не повтор по факту нового commit SHA.

## Источники

1. [Канонический план до правки](https://github.com/applicate2628/mcp-local-hub/blob/271347ed7a336b2a9b42e8b99657591beb503a83/.plans/2026-11/open-pr-integration-20261117.md), current section строки 1–223.
2. [Исходный pipeline audit](https://github.com/applicate2628/mcp-local-hub/blob/271347ed7a336b2a9b42e8b99657591beb503a83/docs/modernization/verification/consolidated-audit-20261201/pipeline_audit.md), датированная область до завершённого Runtime13 binding.
3. [Исторический source bindings](https://github.com/applicate2628/mcp-local-hub/blob/072e1259c7a9ab580ec549f968040c8454dcc0be/docs/modernization/verification/acceptance-final-completion-20261129/source-bindings.json), связывает следующие два публичных payload с ролями runtime7.
4. [Исторический driver](https://github.com/applicate2628/mcp-local-hub/blob/072e1259c7a9ab580ec549f968040c8454dcc0be/docs/modernization/verification/acceptance-final-completion-20261129/payloads/566d0cff60548783a19efa922b65b6a481d541d15ff40107d3c63af36a1bf8d5.txt.template), роли/имена27–51, flags74–83, collect_phase265–320, whole-command deadlines495–517.
5. [Исторический receiver](https://github.com/applicate2628/mcp-local-hub/blob/072e1259c7a9ab580ec549f968040c8454dcc0be/docs/modernization/verification/acceptance-final-completion-20261129/payloads/81c58d0dbd73ef5d16bbc2887a0bb87c82eaa7a9ef817c155ce78692f96012db.txt.template), native budgets204–224, inventory353–395, mandatory401–415, original replay510–527, full phases683–743.
6. Private audit inputs `producer19_data_receiving_audit.json` SHA-256 `306f2f991b911f9b04860799f6247bc58da57351e6d90385142e88365d286abc` и `runtime13_data_receiving_audit.json` SHA-256 `9f65274fc4bd6f8943894116b274d16e6cba01c2c91c83b462ffbcf42dbef29e`, ранее независимо сохранены на Wave в `mcp-consolidation-20261201-v1/audit-inputs/`. В этом проходе прочитаны их сохранившиеся точные локальные копии; свежий Wave-readback не заявляется.
7. Private `latest_continuations_reads.json`, исходная continuation-v34 `2026-12-01T16:30:52.769531Z`, области B2, C и HELD. Используется как датированный источник, не как текущая оперативная очередь.
