# A: точная интеграция, исходная установка и адресная сборка

**Дополнение 30 ноября:** новый полный source graph из 3 872 файлов и обычная сборка CurrentWindowsPackage V4 подтверждены отдельными исходными квитанциями; установленная функциональная приёмка остаётся **NOT_RUN/BLOCKED**. См. [§ 9](#9-полный-источник-и-обычная-v4-сборка) и [full-source-build.json](full-source-build.json). Разделы 1–8 сохраняют границы ранней адресной квалификации; их 28 кампаний не пересчитаны как новые результаты.

Приёмка 29–30 ноября 2026 года связала два текущих публичных parent, одну явную адаптацию тестового census, адресные Go-проверки, метаданные исходной установки и отдельную маркированную сборку. **Это адресная квалификация A + #669. Полный установленный Product, полный состав V4 и сценарии изменения установки этим набором не приняты.**

**Поправка к раннему observer:** отсутствовал только V1-путь identity в корне каталога `bin`. Отдельный getter подтвердил существующую вложенную identity V2, её связь с обеими установленными EXE и неизменность метаданных до/после чтения. Восстанавливать или заново выпускать эту identity по прежнему сообщению об отсутствии не требуется. См. [§ 4](#4-исходная-установка-и-поправка-об-identity).

## Оглавление

1. [Состав и границы результата](#1-состав-и-границы-результата)
2. [Точная интеграция исходников](#2-точная-интеграция-исходников)
3. [Native-история и закрытие ресурсов](#3-native-история-и-закрытие-ресурсов)
4. [Исходная установка и поправка об identity](#4-исходная-установка-и-поправка-об-identity)
5. [Source snapshot и маркированная сборка](#5-source-snapshot-и-маркированная-сборка)
6. [Публичная проекция и воспроизводимость](#6-публичная-проекция-и-воспроизводимость)
7. [Незакрытая область](#7-незакрытая-область)
8. [Источники](#8-источники)
9. [Полный источник и обычная V4-сборка](#9-полный-источник-и-обычная-v4-сборка)
10. [Installed preflight: Cloud-наблюдения и A01 blockers](#10-installed-preflight-cloud-наблюдения-и-a01-blockers)

## 1. Состав и границы результата

**Таблица 1. Фактически полученные области.**

| Область | Получено | Граница |
|---|---|---|
| Точная композиция | Private `2730871e9e806201a95bc2ebe4d70b675ab34c93`, tree `11d21ebc1133e91755af9131fc64d03071c9f6c4`, два parent и одна удалённая census-row | Не прямой неизменённый merge и не полный состав установленного V4 |
| Focused Go | В каждом из default и `test_state_path_env`: 4 корневых теста, 6 подтестов и 1 package PASS; по 44 JSON-события, без FAIL/SKIP | Только точный selector из § 2; это не полный API/CLI набор |
| Baseline backup | Native metadata/private-copy verification; пять задач и выбранные policy/entry paths | Содержимое приватных XML, settings, бинарных копий и журналов в пакет не передавалось; полный V4 backup не заявлен |
| Observer | Сборка собственного caller, чтение исходных владельцев и метаданных | `absence_proved=false`, lifecycle authority отсутствует; Product не запускался |
| Nested identity | 600 B identity V2 и 1 062 B runtime index связаны с исходными образами | Полное runtime tree и original build issuer не квалифицированы |
| Маркированная сборка | Исходный builder выпустил V1 candidate 0.4.65 с independently observed file pins | Candidate не установлен; совместимость со старым установленным комплектом 0.4.67 не следует из этой сборки |

Первичные native records и их исходные хеши находятся в [execution-receipt.json](execution-receipt.json); публичные строки в нём являются объявленной проекцией. [campaign-index.json](campaign-index.json) даёт точную адресацию каждой кампании и каждого исходного receipt. [observations.json](observations.json) связывает итоговые наблюдения с исходными capture pins. Правила независимой проверки и ограничения собраны в [REVIEW.md](REVIEW.md). [1–4]

## 2. Точная интеграция исходников

**Таблица 2. Source composition.**

| Привязка | Значение |
|---|---|
| Parent A / #660 | `004c54b8f564d9cd93a9662a1f8def4f56bbc3d5` |
| Parent recovery / #669 | `9566953d00ba509686caff50ff050bad405731ce` |
| Наблюдённый merge-base | `b74b15b7d85516cc75779b09484c0f7f24908f15` |
| Чистый automatic merge tree | `6f6d68faaa397bef41e8bc2a50653c10cec724c1` |
| Итоговый private commit | `2730871e9e806201a95bc2ebe4d70b675ab34c93` |
| Итоговое дерево | `11d21ebc1133e91755af9131fc64d03071c9f6c4` |

В `internal/api/supervisor_intent_lock_ownership_test.go` удалена ровно одна старая строка для `internal/api/secrets_init_recovery.go:method:*secretsInitRecoveryOwner.locked`. После composition этот owner больше не является отдельным владельцем raw lock. Прочие байты census сохранены: **18 685 B / `d5b22597fc78a9304ac9c630adb759932cd430afae7568e241a5812eff853e47` → 18 583 B / `968c875951ed3a1a8f2d4e1a3207dad504d18129cd027c1df8feb529e28f751e`**. Production recovery `f40c60a79affd1e9c1cb9b61a93c870eea2edec0899cf4c7766169aa1dfe3caf` и recovery-test `db8569cfede6f1a265d1bd5935f62d2d6c010885780be5bc27b57b3d3ce1f4b1` сохранены. [2, 5]

Рецепт с проверками до и после — [SOURCE-RECIPE.md](SOURCE-RECIPE.md), точная самостоятельная дельта — [census-composition.patch](census-composition.patch). В этот evidence packet production-код #669 повторно не включён. Рецепт определяет итоговое дерево; совпадение commit ID дополнительно требует исходной commit metadata. [5]

Фактически исполненный selector:

```text
^(TestSecretsInitRecoveryLockSettlement|TestSecretsInitRecoveryLockAcquireFailure|TestSecretsInitRecoveryLockReleasesOnPanic|TestSupervisorIntentLockOwnershipProductionInventory)$
```

Аргументы: `go test -json -count=1 -p=1 -parallel=1 -timeout 5m -run <selector> ./internal/api`; второй режим добавляет `-tags=test_state_path_env`. Все шесть подтестов принадлежат settlement: success, primary, primary-and-recovery × release-success/release-failure. Два фактических JSON-потока сохранены в receipt. Статус source после прогона пуст. Это проверка адаптированной композиции; перенос результата на другой HEAD/tree требует отдельной привязки. [1–3]

## 3. Native-история и закрытие ресурсов

В историческом наборе разделов 1–5 **28 кампаний и 126 исходных command records**. Для **124 записей** исходный обычный native/reader lifecycle принят как CLOSED, получено **248 исходно измеренных потоков**. Ещё **два потока** прерванного checkout отдельно измерены после физического закрытия и сохранены с этим происхождением. Две исходные ordinary UNKNOWN-записи сохраняют свою первоначальную квалификацию. Все 28 parent controllers впоследствии получены владельцем как reaped с закрытыми capture handles; для второго UNKNOWN это отдельное административное завершение с exit 197. Сводные counts не означают 126 успешных команд. [1, 2]

**Таблица 3. Неуспешные попытки, сохранённые без переименования.**

| Попытка | Исходный результат | Позднейшее действие и граница |
|---|---|---|
| Materialize v1 | FAIL; checkout прерван при бюджете 90 s, ordinary closure UNKNOWN | Физическое закрытие и отдельный postclosure inventory; исходный FAIL/UNKNOWN не повышен |
| Recovery v2 | FAIL/CLOSED: WinError 17 при cross-volume rename | Новый v3 применил штатный `MoveFileExW` с `COPY_ALLOWED`; прежний FAIL сохранён |
| Baseline v1 | FAIL/CLOSED: Set-Acl / module autoload | Отдельная диагностика показала duplicate TypeData; backup не засчитан |
| Baseline v2 | FAIL/CLOSED: mixed-case `PSModulePath` не заменил inherited uppercase entry | Новый v3 использовал `PSMODULEPATH` и успешно завершил backup |
| Source prepare v1 | FAIL/CLOSED: исходный бюджет 240 s, native job terminated и readers закрыты | Частичный экспорт: 3 287 из 3 484 файлов, 197 missing, один частичный файл; успешный v2 — новая попытка |
| Marked build v1 | FAIL/CLOSED: WinPS 5 parser не прочитал UTF-8 builder | Parser failure не является неуспехом скомпилированного Product |
| Runtime admission v1 | FAIL до первого configured step: отсутствовал guessed classic PS7 path | Только HEAD command имеет реальные CLOSED streams |
| Runtime admission v2 | FAIL/UNKNOWN: direct MSIX CreateProcess failure | Failed-step capture files не созданы и не заменены пустыми. Отдельный owner-admin journal подтверждает завершение собственного пустого Python worker; original receipt и physical UNKNOWN неизменны |
| Marked build v2 | FAIL/CLOSED: caller CWD не дал VERSIONINFO | Новый v3 исправил caller CWD; исходный builder не менялся |

Для runtime v2 журнал `92bcbd6a8efee68d45c9da35774f60c36651331d25e7fa2d04d32f33d691fc3e` связывает один retained handle, image, exact argv и birth; повторная identity проверена до `TerminateProcess`, wait и close. Отдельный parent record `917a0e2db8a5baace40244391fd3c21d20745ddf6f7a60597b853618a6473e74` фиксирует exit 197/reaped/capture-close. Они не заменяют ordinary receipt `fdffc3f53fe9d3e6f9f97e18c9efe27a941b48d8581b1305ee9c28b7438cc0dc` или physical record `ee7194076fb6180a09cd89d464c4536dc5df6f97d9c4f07e1166d5b3575bb7c9`. [1–3]

Реконструкция RDC text view допускает только явно перечисленные представления конца строки с **единственным совпадением исходного размера и SHA-256**. Один binary-unsupported NUL-поток получен отдельным разрешённым base64 transport после закрытия оригинала. Все actual tool responses сохранены локально. Изменения округлённых `mtime_ns` в вспомогательном JavaScript parsed view не используются как исходные байты: raw JSON сохранён и разобран с целыми произвольной точности. Первая неуспешная local reconstruction также сохранена. [4]

## 4. Исходная установка и поправка об identity

Baseline manifest: **13 026 B / `2acb3106456effa81f111c56a407ef96d282be9d78dfffec52ba3ffc256ab682`**. Native observer подтвердил выбранные metadata/copy pins и ограниченный protected backup. Liveness и workspace weekly refresh наблюдались Ready/Enabled; autostart, legacy watchdog и hub weekly refresh отсутствовали. Сохранённая policy: `autorun_enabled=false`, `run_desired=stopped`, `strict_mode=false`, `owner_mode=gui`. Эти getters не доказывают отсутствия GUI/supervisor и не являются наблюдением среды уже работающего Product. В конфигурациях сохранены argv и заданные environment overrides; полная унаследованная environment не захвачена. [1, 3]

**Таблица 4. Исходные установленная пара и вложенные документы.**

| Роль | Байты | SHA-256 |
|---|---:|---|
| Entry | 10 347 008 | `07c60551568c356ab7418ee368271fb1eb83d62698adf532490d8b9d86e3bca0` |
| Nested Product | 48 395 776 | `adfcfaa0c534650489f20c869251df84e527cd15880700ee2f71bb7022be2219` |
| Nested identity V2 | 600 | `077b6eb8f66e4986b32a9f827ee858a3529454432dee5ee324a3d94b7d1305cb` |
| Runtime payload index | 1 062 | `7f5561da5892891bcf622bd831a95500008b7fdca0cf1649982eb32f9e9170bb` |

Identity описывает Product **0.4.67**, commit `b01b4969940bf3a3d8cc36f39e35de0043857081`, build date `2026-11-24T19:32:51Z`, source epoch `7ae7e0d2c98ecc2639f0a6c2d06e57fbef4b4833f15b679fc43fa89ba110aa20`. Runtime index имеет schema `hub-runtime-payload-v1` и компоненты Python/uv. Отдельный getter связал четыре before/after operands; полные runtime members этим не прочитаны. Две private supplemental copies остались native. В пакет вошли только metadata, в том числе pin private supplement manifest: **5 504 B / `76a8ac7ee0bfb3281a6b0ff8c99c2dfd438ecee893261064c662dc5e0f825bf5`**; его contents не получались. [1, 3]

В ранних records сохранены исходные метки `OLD_TWO_FILE_PRODUCT_OBSERVED` и `NOT_ADMITTED_BASELINE_IDENTITY_ABSENT`. Это результаты ограниченного V1 observer, а не описание всего фактического установленного комплекта с nested identity V2. Поправка добавлена отдельно и не переписывает прежние capture bytes. [3, 4]

Два audit-log metadata operands до/после совпали по наблюдённым размеру, SHA-256 и mtime. Содержимое журналов не передавалось; равенство этих двух operands не является универсальным доказательством отсутствия всех побочных эффектов. [3]

## 5. Source snapshot и маркированная сборка

Успешный экспорт source v2: **3 484 файла**, tracked status пуст, `dirty=false`, exact private HEAD/tree из таблицы 2. Source epoch: `0b3fa46ac416fcd00601089ad075ba778123e964e10bb47d2a0473bb39c75f2c`; исходный snapshot **443 970 B / `8b87700aa20ae3a71063370de376ede23116bb3430ebc15a6e1c569911159ebd`**. Карта путей совпала с отдельно полученным NUL Git tree; partial-export history сохранена отдельно. Полные наблюдённые input maps опубликованы, но они перечисляют выбранные pins, а не транзитивное замыкание всех входов сборки. [1–5]

Runtime admission v3 наблюдал PowerShell Core 7.7.0 с пустым списком parser errors для unchanged `build.ps1`. Успешная marked build v3 использовала source CWD. Build ID `b6d85ddf018c40d39c9a66ffeb4a4458`, build date `2026-11-29T23:35:09Z`, release **0.4.65**, identity schema **V1**. [1, 3]

**Таблица 5. Выпущенные, но не установленные candidate bytes.**

| Роль | Байты | SHA-256 |
|---|---:|---|
| Launcher | 10 278 912 | `c85ac9ad79d83780c8cd3d2eef3cf8f55c9735fccb6a7b8edb605937696545e8` |
| Product | 46 622 208 | `ce46c0542d0483953815da048a813212b362613c63bbfc36782fe7fe859f735f` |
| Product identity | 295 | `9dfe9dc1b18ac52cd848440fc3009a766415b0e159c72a89a6943bf3fb8239a1` |
| Marked build output metadata | 1 238 | `23cb5763bcc3cd56db3120dcd87b54a4512260d614deaf0248bee62a7ee649f1` |

Registry projection SHA-256 `d0f7737456d44b5c3b84b699c7623a00c08e8b00f504c2eef83a460adddf2604`. Исходная квитанция сборки — `2c7c0eb1a752dd02f696505cd53e67a3af3030f6b2be63b3c7b5b8963d159d15`. Дополнительный native metadata getter отдельно подтвердил хеш результата, поэтому его original bytes получены без повторной сборки или чтения candidate images. [1–3]

## 6. Публичная проекция и воспроизводимость

Исходные оригиналы и actual tool responses сохранены отдельно. `execution-receipt.json` получен только объявленными буквальными заменами ролей в строках и ключах исходного объекта; `artifact-bindings.json` содержит исходные prefix hashes/counts и отдельные хеши каждого публичного файла. Случаи actual username/SID, work root, installed Product/state paths и private/native control roots заменены смысловыми ролями. Public текст не является byte-exact original capture. [1, 4, 6]

Большие source-table/inventory operands вынесены в отдельные файлы. Receipt содержит именованные whole-text ссылки с exact original bytes/SHA и указанием преобразования. В final Git tree NUL-разделители представлены LF; обратное преобразование проверяется по исходному SHA. Более ранняя parent tree уже имела LF и сохранена побайтно. Base64 transport воспроизводим из exact final NUL bytes и не используется для скрытия путей. Private source exports, резервные XML/settings/images, credential/session values и log contents не публикуются. [4–6]

Публичные copies скриптов с заменёнными путями явно отмечены как **PUBLIC_ROLE_PROJECTION_REQUIRES_REHYDRATION** в [source-bindings.json](source-bindings.json). Они не исполнялись в таком виде. Их native executed originals имеют собственные pins; для повторного применения требуется восстановить роли и проверить original SHA. `installed_observer_authored.go.txt` — сохранённый authored input до native gofmt; native formatted source и compiled image имеют отдельные наблюдённые хеши. Совпадение форматированных байтов с authored copy не заявляется. [6] Архив имеет расширение `.go.txt`, чтобы публикация свидетельств не добавляла Go-пакет в Windows-сборку `./...`. Для намеренного использования копию нужно перенести в отдельно проверенное место сборки; её байты и исходные native pins сохранены.

Правило `census-composition.patch -whitespace` применяется только к синтаксису этого exact unified-diff evidence patch: его context-префикс space перед исходным tab сохраняется, а production-код не изменяется.

Проверить сохранённые публичные bytes можно data-only helper:

```text
python -I -S -B verify_public_packet.py --repository-root <checkout>
```

Helper читает только packet files, проверяет длины/SHA/Git blob и обратимые представления tree/transport. Он не выполняет native scripts, Go-тесты или команды из receipt. Полный reviewed index, включающий сам `artifact-bindings.json`, и staging payload сохранены локально для root; текущий packet не сообщает о своей последующей публикации до отдельного gate/readback. [6]

## 7. Незакрытая область

Полная установленная функциональная приёмка требует выбранного полного source composition, сохранения доменов #637/#659/#669/#671, оригинального build issuer и полного runtime/backup admission. Private273 и успешная scoped V1 build не заменяют эту область. Исторический Source52 является воспроизводимым dependency baseline; сам по себе он не предписывает заменять им более новый полный состав и не получает новую квалификацию от текущих focused tests. [4, 7]

В этом наборе не выполнялись installed ON/OFF/change/upgrade/recovery сценарии Product, полный API/CLI suite или новая квалификация удержанных B-контуров. Исходные owner/absence результаты и два ordinary UNKNOWN сохранены. Позднейшая полная композиция, новый source issuer и обычная V4-сборка теперь имеют отдельные head/tree, pins и original receipts в § 9. Установленные сценарии ими не закрыты. [1–4, 8]

## 8. Источники

1. [execution-receipt.json](execution-receipt.json) — проекция полных принятых original control/capture records; исходные хеши обозначены отдельно.
2. [campaign-index.json](campaign-index.json) — exact native receipt/config pins, counts, qualification и индексы потоков.
3. [observations.json](observations.json) — извлечённые результаты с original capture bindings; [marked-build-output.json](marked-build-output.json) — отдельная проекция pinned build metadata.
4. [REVIEW.md](REVIEW.md), [receiving-provenance.json](receiving-provenance.json) — правила получения, известные ограничения, precision/EOL bridge и scope erratum.
5. [SOURCE-RECIPE.md](SOURCE-RECIPE.md), [source-composition.json](source-composition.json), [source-snapshot.json](source-snapshot.json), [source-final-tree.tsv](source-final-tree.tsv) — точный source recipe и оригинальные operands.
6. [source-bindings.json](source-bindings.json), [projection-roles.json](projection-roles.json), [artifact-bindings.json](artifact-bindings.json) — original/public identities и deterministic transform.
7. [V4 registry #671](https://github.com/applicate2628/mcp-local-hub/blob/d4b20539420e2e5f6abb839819a4a797482a257a/windows-product-artifacts.json), [исторический source capsule](https://github.com/applicate2628/mcp-local-hub/tree/01b4e915af6439e4c5e7c5c880a6d4885a2dbd3a/docs/modernization/verification/composed-functional-source-20261126/source52-363b), [предыдущая A-приёмка](A-HISTORY.md) — отдельные исторические области. Сопоставление с ними не является свежим native admission.

8. [full-source-build.json](full-source-build.json) — отдельная source/build lineage, точный рецепт полного графа, 44 проецированных original captures, исходные и публичные hashes, границы на момент source/build freeze.
9. [installed-preflight.json](installed-preflight.json) — позднейшие selected metadata, исходные pins, сохранённые backup failures, Cloud API correction и открытые A01 blockers.

## 9. Полный источник и обычная V4-сборка

Это отдельное продолжение после ранней private273/V1 области. **Получены полный исходный граф и обычная сборка CurrentWindowsPackage V4; установленная функциональная приёмка не выполнялась.** Все привязки, пять точных patch-переходов, восемь A preimage/postimage и complete capture projections находятся в [full-source-build.json](full-source-build.json). [8]

### 9.1. Восстановленный граф и новая приватная композиция

Первый прямой строгий импорт сохранился как **FAIL/CLOSED: 4 команды / 8 потоков**, exit 128; отсутствовал исторический parent `afdf474930da60080e9aa132a3a373fcf2009bab`. Original receipt SHA-256 — `2b5eab0cd5f548f13067f59c6d4c8593843f49c828be0122ec5ce4d5d2efd974`. Неизменённый decoder восстановил граф снимка P02. Последующий source-only pack содержит ровно **4 106 объектов: 273 дерева + 3 833 blob, без commit**; он прошёл тот же `index-pack --strict`. `history_complete=false` сохранено. [8]

**Таблица 6. Точные деревья нового рецепта.**

| Состав | Tree |
|---|---|
| P02 | `645ddcd88647b8c628ec966f037762886bd56b31` |
| После пяти exact patches: Source52, 3 867 файлов | `51258ebd9ad3a654418b6ecb9163947734ef0314` |
| Source52 + восемь A-путей, 3 872 файла | `5fdf526a8b89008624efadfd0f98287d5045398d` |

Три существующих пути изменены, пять добавлены, остальные 3 864 пути сохранены. Все 3 872 materialized файла — **111 712 871 Б** — проверены по полной карте. Новый **приватный** baseline `21b2d31c287768e2e1fce88208b7913ac1398799` имеет реальный parent `2bfc4a7bb6bc61db1f7de713368b6db1916fc334`; его приватный child `c9e3be924f32a0e639ef0ac94234f9a586f0fa7a` содержит итоговый tree из таблицы 6. Эти commits не выдаются за опубликованные или за восстановленную историческую commit identity. Рецепт определяет байты и tree; обычная новая commit metadata определяет новые commit IDs. Production-код в этом дополнении повторно не публикуется. [8]

Новый штатный source issuer: epoch `73d40fea5f32c43b5d639013a9ebfdd2e90e7c2c5c2ca4348ab8b4aef91e9d0b`; snapshot **493 330 Б**, SHA-256 `ffc54fea03adf07357e9d64c746bf6f07db4ee9674196b0fdfa6299576905c55`; `file_count=3872`, `dirty_selected_source=false`. Epoch прежних 3 484 файлов и их результаты сюда не перенесены. [8]

### 9.2. Исходная обычная сборка

**Таблица 7. Шесть отдельных успешных source/build фаз.** Закрытие внешних controllers отдельно получено Root; эти counts не включают сохранённый первый failed strict import.

| Фаза | Команды / потоки | Результат |
|---|---:|---|
| Source-only snapshot import | 6 / 12 | PASS/CLOSED |
| Пять патчей, восемь A-путей, полная materialization | 5 / 10 | PASS/CLOSED |
| Новый source export и проверка | 8 / 16 | PASS/CLOSED |
| Получение двух runtime-архивов | 2 / 4 | PASS/CLOSED |
| Source-bound runtime plan | 4 / 8 | PASS/CLOSED |
| CurrentWindowsPackage V4 | 5 / 10 | PASS/CLOSED |
| Всего | **30 / 60** | Только указанные области |

Обычная release version — `0.4.67+qa.20261130`, архитектура amd64, без test-state flags. Исходная дата запроса сборки `2026-11-30T01:44:46Z`, BuildID `646d30cf19ae4959b1896911d2fde9d9`. Native receipt SHA-256 `032ca90cab19064e6100524d9161fa48baa5f60689467cd661183b6e72a34854`; четыре наблюдённые карты по 28 входам совпали, source status пуст. Это набор выбранных pins, а не транзитивное замыкание всех build inputs. [8]

**Таблица 8. Основные точные выходы новой сборки.** Пути относительно её отдельного output root.

| Выход | Байты | SHA-256 |
|---|---:|---|
| `mcphub.exe` | 10 361 856 | `1245382fd5e31d4ec25139e9305b2e4870ec5ab426c538408194627ecd726b83` |
| `mcphub-product/mcphub.exe` | 49 453 568 | `6f588ecabcc6de6e507b52ad47a6f8b78bd3991636e0438c6cef677dd59e885e` |
| `mcphub-product/windows-product-identity.json` | 612 | `f7d643afa69ae73249ad9e456bd5fdec43b48ef7a0f568eaaab4b64e94d3da70` |
| `mcphub-product/runtime-payload.json` | 1 062 | `7f5561da5892891bcf622bd831a95500008b7fdca0cf1649982eb32f9e9170bb` |

Штатный builder через production `InspectRuntimePayload` проверил новый runtime cohort. Original Stage содержит **940 файлов: 921 Python + 14 uv + 4 descriptor/inventory + 1 index**. Отдельный binder проверил восемь образов/metadata и это количество; он не объявляется повторным полным обходом или запуском runtime. Равенство нового и старого runtime-index SHA не квалифицирует старое установленное runtime tree. [8]

### 9.3. Предел исходных данных и установленный остаток

В новом JSON опубликованы проекции **44 complete original streams / 36 671 исходный байт** для index-chain, source export, runtime plan и build. У каждого потока есть отдельные original UTF-8 и public UTF-8 length/SHA/Git-blob pins. Для snapshot и runtime-fetch использованы уже сохранённые измеренные квитанции и результаты; новый полный raw capture set для них не заявлен. Полная lineage v2 остаётся неизменным частным исходником; её SHA не является SHA публичного JSON. Явные роли `@WORK@` и `@NATIVE_JOB_MODULE@` заменяют только объявленные литералы, включая их конкретные JSON-escaped представления. [8]

Попытка полного private backup сохранилась как **FAIL/CLOSED**: 4 команды / 8 потоков, receipt `76f8e43a1c8bb252ea0400e201204d1f4c91fec9afc5f9dadd4d2ac69217af95`; общий no-reparse guard отказал на существующей ссылке Codex. Установленные файлы этой попыткой не менялись, частичные private copies сохранены. На момент freeze новая typed-link адаптация backup и свежие owner observations ещё **NOT_RUN**. Ошибка backup не переименована в успешную приёмку. [8]

Отдельный закрытый metadata getter подтверждает сохранённые `autorun=false`, global `run_desired=stopped`, одновременно `gui_server.hub_endpoint_enabled=true`; в raw intent **41 daemon-row, 6 stop rows и 27 legacy watermarks**. Среди маршрутов Root выделил LSP, Serena и удержанные B-контуры. Здесь опубликованы только выбранные flags/counts и original pins, без task names, портов, workspace routes и PIDs. Сохранённые значения не доказывают пустой fleet, отсутствие владельцев или среду работающего Product; прежние метаданные не дают полномочий изменять удержанные контуры. [8]

Установленные ON/OFF/change/upgrade/recovery и итоговый inverse/restoration требуют собственных фактических результатов. Для GUI `tombstone`/port 0 и unsupported active probe не означают absence; original callback/Close/release результаты должны быть получены отдельно. `installed-acceptance.json` этим трёхфайловым дополнением не создаётся. **Общий статус A не повышается до готовности.**

## 10. Installed preflight: Cloud-наблюдения и A01 blockers

**Установленная функциональная приёмка остаётся NOT_RUN/BLOCKED.** Этот раздел продолжает freeze § 9; прежние source/build bytes и их отдельный LOCAL DATA peer PASS сохранены. [installed-preflight.json](installed-preflight.json) содержит выбранные metadata и original pins. Содержимое private configs, резервных файлов, reparse payloads, OS identifiers, портов и PIDs не публикуется. [9]

### 10.1. Сохранённые кампании и точная диагностика

**Таблица 9. Новые исходные closed кампании.** Counts относятся только к этим пяти кампаниям; ранее сохранённый backup FAIL `76f8…` остаётся отдельным.

| Кампания | Команды / потоки | Исходный результат | SHA-256 original receipt |
|---|---:|---|---|
| Full backup native v3 | 4 / 8 | FAIL/CLOSED | `3c06ad76f7013f3d3c091f3fc0fc6e75a5a566431be1d80510ea5f640cc2d038` |
| PowerShell ancestor metadata | 2 / 4 | PASS/CLOSED; metadata only | `97643dd41fbfa4256a56d10c8a2affeb4407e001a81f3a9efaa71bc013c36ae5` |
| Native reparse tags | 2 / 4 | PASS/CLOSED; metadata only | `33b6daf0363d508a332bd06ee4e7040786ed75e2cf4d9d41338e4974ac9fe425` |
| Full backup native v4 | 5 / 10 | PASS/CLOSED; private copy DATA prerequisite | `a1d7bfa3c4d42de6608868ff65d6ef7790ff00bdb06f947466d3e9211beb2885` |
| Fresh owners v1 | 5 / 10 | PASS/CLOSED; моментальные reservations released | `736309e4ce1301981b90017d2fa59f9e0e399ac57a14985c1544e17c23a67690` |

Сохранены все **36 исходных потоков / 14 703 Б** для **18 команд**, совпадающие с измеренными полями receipts. Отдельные actual root-receiving records подтверждают исходные exit/reaped/capture-close; они не заменены выводом из текста getter. Public JSON передаёт pins и выбранные поля, без полного raw-содержимого этих metadata-потоков. [9]

Backup v3 остановился на прежнем `REPARSE_PATH_REQUIRES_ROOT_REVIEW`; полная копия не принята. Частичные private copies сохранены. Последующий PowerShell getter показал reparse attributes на шести из девяти компонентов физической цепочки. Native getter прочёл девять исходных handles и закрыл все девять: три записи имели tag 0, шесть — Cloud tags `9000701a`, `9000601a` или `9000e01a`; ни одна из этих девяти записей не имела name-surrogate semantics. Это отдельные диагностические наблюдения, не успешное завершение прежнего backup. [9]

**Поправка к Python `ordinary`:** прежняя метка описывала ограниченный API-visible view и не доказывала отсутствие Cloud reparse tags. Microsoft описывает compatibility views, которые по умолчанию скрывают Cloud reparse points от обычных приложений, и различает reparse points и symbolic links; Python 3.15 `lstat` отдельно оговаривает name-surrogate links. Это документированное объяснение различия API-наблюдений, а не новая квалификация прошлой физической истории. Исходные Python records не переписаны. См. [Microsoft, Compatibility with applications that use reparse points](https://learn.microsoft.com/en-us/windows/win32/cfapi/build-a-cloud-file-sync-engine) и [Python 3.15, os.lstat](https://docs.python.org/3.15/library/os.html#os.lstat). [9]

### 10.2. Полученные DATA prerequisites

**Full backup native v4 — PASS/CLOSED.** Исходный controller завершился с exit 0 и был reaped; его capture handles закрыты. Отдельный Cloud admission получил и закрыл все девять исходных handles, дважды прочёл те же 48 527 Б и получил одинаковый SHA-256 `0ed5cdcbefd7f58710e53c98329c7b837103c84ad4268551a261220dc3efc525`. Admission не создавал backup и не вызывал provider/config setters; следующая отдельная команда выполнила полный private backup. Его original completion сообщает две cohorts, 46 client paths, две prefix tasks и `blockers=[]`. Private full manifest имеет 1 736 479 Б и SHA-256 `3fc998da251ef5fbedb550f571f9b70f2567b4defbe80a272c4f5f2283e4ad25`; публичный assembler его не читал и не переносил. Pin получен из исходного stdout и затем повторно связан admission следующей кампании. Это принятая DATA-копия с two-pass metadata, без установленного Product запуска, без доказательства уже исполненного inverse/restoration и без ретроспективной квалификации старого builder. [9]

**Fresh owners v1 — PASS/CLOSED, обе reservations освобождены.** Actual config с SHA-256 `5f23093ece71ffa30d043c6908cd5ba93883997f2a726985d972112fd04e5297` проверяет девять pins на каждом шаге. Существующий hash loop связывает и точный successful backup receipt `a1d7bfa3…`, и full manifest `3fc998da…`; code и configured environment прежние. Объём configured environment не выдаётся за полный inherited environment. [9]

GUI callback действительно entered, вернул `returned_absent=true`, а final error, включающий исходный release, равен null. Прежняя unsupported active observation для tombstone/port-zero остаётся отдельным отказом и не служит основанием absence. Supervisor прошёл original Quiet Acquire с held=true, Validate без ошибки и полным Release с закрытием исходных allocations. Прежняя occupied-observation failure также сохранена. Эти факты относятся только к моменту удержанных reservations; после release они не передают lifecycle authority, не доказывают отсутствие всех процессов и не разрешают позднейшую Product mutation. Старые UNKNOWN не объявлены superseded. Missing lock leaf мог создаваться самим исходным примитивом; blanket no-side-effects claim не делается. [9]

Два исходных audit metadata records до и после fresh-owner campaign совпали по bytes, SHA-256 и nanosecond mtime. Сравнение выполнено по retained `raw_text` JSON с целыми Python без округления; публичные mtime записаны десятичными строками. Native getter читал log bytes для SHA, но raw log contents не передавались DATA receiver и не публикуются. Совпадение относится к этим двум записям и этому интервалу, без исключительной причинной атрибуции. [9]

Две новые кампании добавляют **10 команд / 20 потоков / 6 892 Б** к прежним трём. Отдельная staging campaign не включена в итог таблицы 9. Freeze source/build § 9, прежний четырёхфайловый draft и все неудачные backup originals сохранены без изменения; их исторические NOT_RUN/FAIL не переписаны. [9]

### 10.3. Два открытых A01 blocker

Оба вывода привязаны к private source `c9e3be924f32a0e639ef0ac94234f9a586f0fa7a`, tree `5fdf526a8b89008624efadfd0f98287d5045398d`. Их scope — source review, без installed запуска. [9]

1. **Controller и original receiving.** Текущий конфигурируемый runner всегда использует ordinary Job. Existing named/deferred primitive уже есть, однако конкретный A01 caller ещё не связывает действительный launch envelope, исходный foreground wait/file captures, successor evidence и timeout/failure disposition. Ordinary outer Job может удержать и затем завершить уже переданный Product successor. Guard, runner и Job flags не меняются; иной console flag либо proof-shaped callback сами этот контракт не закрывают.
2. **Saved fleet и B HELD.** Successful `setup --clean` запускает plain `supervise`; сохранённые OFF/global stopped не подавляют startup reconciliation. `backend_run_hold` отказывает всей Product transaction даже при settled hold, поэтому не служит обходом для deployment-only. Сохранённый fleet содержит удержанные B-маршруты; свежая owner absence сама не разрешает новый fan-out.

Полученные successful backup и fresh-owner snapshot закрыли только свои DATA prerequisites. До отдельного разрешения этих двух границ установленная ON/OFF/change/upgrade/recovery приёмка и её inverse/restoration не объявляются выполненными. Старый установленный комплект описывается как entry/Product + nested identity V2 + runtime index; новый backup не восстанавливает задним числом квалификацию его builder. [9]
