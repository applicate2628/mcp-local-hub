# Сохранённая история собственной A-секции PR #660

Исторический текст до текущего bounded этапа; исходный PR body сохранён локально. Возможные path роли являются объявленной проекцией. Последующие qualified records не переписывают эти прежние границы.

<!-- native-public-recovery-20261130:start -->
## Public Restore: адресная native-приёмка — 30 ноября 2026

Опубликован [`004c54b8f564d9cd93a9662a1f8def4f56bbc3d5`](https://github.com/applicate2628/mcp-local-hub/commit/004c54b8f564d9cd93a9662a1f8def4f56bbc3d5), parent `a88a608721b4499358d3b73e2accd375e213d948`. Неизменённый native gate — **PASS/CLOSED**, receipt `606c9d4d1cb026f68241e8b7dc28a739de87e41f9e8086fbdb85a188465b86be`. Полное обратное чтение **13 файлов / 538 905 B** подтвердило bytes, SHA-256, Git blobs и дерево; самостоятельная сверка root PASS.

[Полный пакет и границы](https://github.com/applicate2628/mcp-local-hub/tree/004c54b8f564d9cd93a9662a1f8def4f56bbc3d5/docs/qualification/install-scheduler-generation-20261123/native-public-recovery-20261129). Реально исполнен Source `1285ed13` с четырьмя явно связанными overlay-файлами; index tree `5512c3bab28aeb205e078d647f7add8093dfd78f`. В default и test_state_path_env — по **1 root + 1 package PASS**, без FAIL/SKIP. Подготовка, исполнение и приём снимков — три кампании: **27 команд / 54 потока / 3 исходных контроллера CLOSED**.

Публичный Ensure создаёт собственную QA-задачу с реальной текущей учётной записью; Ready и XML подтверждены. Restore при занятой задаче возвращает типизированный отказ замены, сохраняет задачу и защищённый recovery snapshot. После отдельно разрешённого единственного Delete подтверждено отсутствие; повторный публичный Restore не создаёт задачу неявно. Два исходных snapshot JSON и XML сохранены. Постфактум подтверждены их байтовые идентичности и соответствие XML Go-export; равенство raw JSON до/после cleanup не заявляется.

Исходный whitespace FAIL и отказ native pre-push сохранены. CRLF объявлен только для двух точных XML-путей с сохранением обычных проверок пробелов. Два вложенных литерала workroot заменены явно описанной ролью; выполненные оригиналы неизменны. Прежний `36db16b7` сохранён приватной локальной ссылкой.

**Интеграция и системная приёмка остаются открытыми.** Согласовать варианты census при объединении актуальных #660 + #669, зафиксировать итоговые head/tree и проверить затронутые roots. Принятые временные overlays не доказывают прямой merge текущих heads. Полный установленный OFF, setup/watchdog, strict recovery, календарь, действия и журналы по-прежнему требуют отдельной функциональной приёмки.
<!-- native-public-recovery-20261130:end -->

<!-- native-public-recovery-trash-20261130:start -->
## Сохранность Restore — 30 ноября 2026

После точного чтения 13 опубликованных файлов семь собственных неиспользуемых транспортных копий перенесены в `@TRASH@`: **2 474 226 B**. Для каждого пути проверены размер/SHA-256 до и после, а также отсутствие исходного файла.

| Транспортная копия | Байты | SHA-256 до и после |
| --- | ---: | --- |
| `a660-native-public-recovery-publication-payload-20261129-root38-v2.json` | 1042320 | `bc0b484719ee996ddd1c7b491add330e7e94030b0242bef8b678e2f3f3cdd249` |
| `a660-native-public-recovery-publication-payload-20261129-root38-v2.json.gz.b64` | 153612 | `b02601fdd4af5997d03260a95e30d036c053ed79e34ac2e40cff2f62647a1519` |
| `a660-native-public-recovery-whitespace-payload-20261129-root38-v3.json.gz.b64` | 22620 | `046d17c5efa72c8c113214de5ff9deef3a139bd7dbdb5b7c241bd207e049760d` |
| `a660-native-public-recovery-whitespace-payload-20261129-root38-v4.json` | 100654 | `23b8303e0844f455e58d10d7b7f5f716ec275b446ec7988b2a774e2792d20b17` |
| `a660-native-public-recovery-whitespace-payload-20261129-root38-v4.json.gz.b64` | 22668 | `46450586ac2da886e30c1a0315d7893eaf0d15582e2f6353678cecd74ee3aafa` |
| `a660-native-public-recovery-escaped-prefix-payload-20261129-root38-v7.json` | 999932 | `491769607d9ebfae2769c3cd135e4f2443a14c936e20b04b4948b2552d249653` |
| `a660-native-public-recovery-escaped-prefix-payload-20261129-root38-v7.json.gz.b64` | 132420 | `c7ee0f80584e2baf099199c1f4a7db2c8333a9ef0012b41000e26c1f72acd030` |

Disposition: **2 команды / 4 потока PASS/CLOSED**, original controller reaped/captures closed; receipt `4108315b5c79f74f41f33c10b8d7d552b2c71e3d773ee1d53cf8ddf16d2fe0da`. Для ненужного транспорта v3 отдельно подтверждено отсутствие его run и staging result. Оригиналы, активные checkout, индексы, private 36db и два recovery snapshot сохранены. Удерживаемые области B не затрагивались; trash не очищался.
<!-- native-public-recovery-trash-20261130:end -->

<!-- census-inventory-accepted-20261129:start -->
## Приёмка пары и установленное наблюдение — 29–30 ноября 2026

Опубликован [`a88a608721b4499358d3b73e2accd375e213d948`](https://github.com/applicate2628/mcp-local-hub/commit/a88a608721b4499358d3b73e2accd375e213d948), parent `1285ed13480f38726b0210dc5c53f40bbb461fc0`, tree `6a3c888429c60b5bae225edcd1f645f54f5a4e7f`. Неизменённая штатная проверка отправки — **PASS/CLOSED**; receipt `b4560debb8d3a506e9b6c387a2e37dc92e5263bac98f817e71804d504e0d81ff`. Полное чтение GitHub подтвердило **25 файлов / 1 411 631 B**: точные bytes, SHA-256, Git blobs, дерево и parent. Самостоятельная сверка root также PASS.

**Census и пара #660 + #669.** [Пакет свидетельств](https://github.com/applicate2628/mcp-local-hub/tree/a88a608721b4499358d3b73e2accd375e213d948/docs/qualification/install-scheduler-generation-20261123/supervisor-census-pair-20261129) сохраняет первоначальный FAIL: census пропускал двух уже существовавших владельцев блокировки — `AcquireSupervisorLockQuietObserved` и `ReadOccupiedSupervisorLockOwner/func-lit#1`. Минимальная правка добавляет две строки test inventory; production не менялся. После исправления в каждом режиме:

- standalone: **1 root + 1 package PASS**;
- точная временная пара с двумя исходниками #669: **4 roots + 6 subtests + 1 package PASS**.

Семь исходных кампаний / 76 команд / 152 потока закрыты; исходный FAIL сохранён. Файлы production из #669 остаются в отдельной композиции и не перенесены в этот PR. Это адресная квалификация на явно связанных исходниках, без нового полного прогона прежних 464 PASS.

**Установленная среда: только наблюдение.** [Inventory](https://github.com/applicate2628/mcp-local-hub/tree/a88a608721b4499358d3b73e2accd375e213d948/docs/qualification/install-scheduler-generation-20261123/native-installed-inventory-20261129) связывает две закрытые кампании, 9 команд / 18 потоков. Обнаружены liveness и workspace weekly-refresh: Ready, Enabled=true, действие указывает на установленный Product вне тестового checkout. Supervisor, watchdog и отдельная weekly-refresh отсутствовали. Сохранённая политика: autorun=false, run_desired=stopped; intent: strict=false, owner=gui. Реальные StartBoundary записаны; отсутствующие XML Enabled представлены как отсутствующие, а не подменены значением true. Принадлежность установленного бинарного файла тестовой композиции, выполнение действий и полный установленный сценарий OFF не подтверждены.

Неопубликованный f40 сохранён приватной локальной веткой. Его native gate FAIL и отдельная диагностика четырёх machine-path строк различаются в описании. Две публичные копии helpers используют явную роль `@WORK@`, требуют точного восстановления перед исполнением и не объявлены выполненными; оригиналы и их хеши сохранены. Политика, gate и выполненные тесты не менялись.

**Остаток A:** legacy cleanup, остановка по порту, dry-run, setup/watchdog, strict autostart/recovery, WeeklyRefreshSet, явные удаления, оставшиеся XML-ветви и полный установленный OFF с реальными действиями/журналами остаются открытыми. Общие задачи установленного Product требуют отдельно определённой области функциональной приёмки.
<!-- census-inventory-accepted-20261129:end -->

<!-- census-inventory-trash-20261130:start -->
## Сохранность census/inventory — 30 ноября 2026

После точного чтения 25 опубликованных файлов шесть собственных неиспользуемых транспортных копий перенесены в `@TRASH@`: **3 262 863 B**. Для каждой проверены размер/SHA-256 до и после и отсутствие исходного пути.

| Транспортная копия | Байты | SHA-256 до и после |
| --- | ---: | --- |
| `a660-census-pair-publication-payload-20261129-root38-v1.json` | 2368274 | `212d434a762010e5fd17ff1f90700f6f22d06f70b023bf128362162d153252a9` |
| `a660-census-pair-publication-transport-20261129-root38-v2.b64` | 265188 | `0fb62f70f6b57fe71b0bd4fc343bc11b54d323fdeaaaab83c7e061dacee45aa5` |
| `a660-installed-inventory-publication-payload-20261129-root38-v2.json` | 352058 | `f825e34c50db0e852db700db6b8c164e6eaaa2b7b7f280b55ebe36977c8b5685` |
| `a660-installed-inventory-publication-payload-20261129-root38-v2.json.gz.b64` | 65872 | `0de0ab1e4adf7791f36c9295466c7408054d8f4bbb3a9f0314815f5dbb0ad9a8` |
| `a660-installed-inventory-projection-payload-20261129-root38-v3.json` | 173599 | `1da131412eb23e8518c873e9fadf82b066b887660f390329591d9f580d173cc0` |
| `a660-installed-inventory-projection-payload-20261129-root38-v3.json.gz.b64` | 37872 | `3b528a223b10cbebb77bc12da13e7eaaff996042a9eb8377eed0c9d05193a052` |

Disposition: **2 команды / 4 потока PASS/CLOSED**, original controller reaped/captures closed; receipt `bbc413397964caa666ecbc74007de4ecb8ac5689a40d879da290c83f41dc99aa`. Активные checkout, оригинальные receipt/config/captures, индексы, private f40 и данные восстановления сохранены. Переставленные блоки неуспешного транспорта сохранены вне trash; точный механизм той перестановки не установлен. Удерживаемые области B не затрагивались; trash не очищался.
<!-- census-inventory-trash-20261130:end -->

<!-- settings-off-transport-trash-20261129:start -->
## Сохранность Settings/OFF — транспорт убран 29 ноября 2026

После полного точного обратного чтения **17 Settings + 10 OFF файлов** шесть собственных неиспользуемых транспортных копий перенесены в `@TRASH@`; **5 112 389 B**. До переноса проверены все исходные размеры/хэши и отсутствие конфликтов назначения; после — отсутствие каждого исходного пути и равенство размера/SHA-256 в trash.

| Транспортная копия | Байты | SHA-256 до и после |
| --- | ---: | --- |
| `a660-start-settings-independent-payload-20261129-root38-v2.json` | 1700593 | `a2b3c440814223bb1dc32ce8a9777c58a572905329b12a5532add926d16e9ee6` |
| `a660-start-settings-independent-payload-20261129-root38-v2.json.gz.b64` | 249636 | `41ad2603d1fb743630730a5bd0395d3d3cedf6d0c59a973973e3c64bf88d682c` |
| `a660-start-settings-projection-payload-20261129-root38-v3.json` | 2117452 | `24c20780d18d966c8af30d6601b9493de128099297842cd977bb779cca8cfe02` |
| `a660-start-settings-projection-payload-20261129-root38-v3.json.gz.b64` | 285296 | `cc68f5cb0acb2afb978684109bf913b7dcc381534ae08cf729336c8a7235662e` |
| `a660-native-off-publication-payload-20261129-root38-v2.json` | 662384 | `61b4bd99e6d3242bb84460c74ff956453592654e80d5767c5b3ab95270db0484` |
| `a660-native-off-publication-payload-20261129-root38-v2.json.gz.b64` | 97028 | `52ababb382196e96e92b40f5e959e12e498c1cc24e545b8530288753e7538035` |

Кампания disposition: **2 исходные команды / 4 потока PASS/CLOSED**, receipt `16c7694e5bce9bf37b0a8e06ff55ede33554e1487cb78ff135260b4cb290af5f`; original controller reaped/captures closed. Активные checkout, original receipt/config/capture, проверенные исходники и данные восстановления сохранены, в том числе неопубликованный d602. Индексы и действующие входы следующей приёмки сохранены. Ресурсы B не затрагивались; trash не очищался.
<!-- settings-off-transport-trash-20261129:end -->

<!-- native-autorun-off-20261129:start -->
## Autorun OFF: настоящий Scheduler, собственная QA-задача — 29 ноября 2026

**Опубликован [`1285ed13480f38726b0210dc5c53f40bbb461fc0`](https://github.com/applicate2628/mcp-local-hub/commit/1285ed13480f38726b0210dc5c53f40bbb461fc0)**, parent `23b5e1ab983fbabb909f23dc60ec2d8c32563b82`, tree `452502d8e39e0d5388d326d5f8e586bfdb9c39ba`. Неизменённая штатная native-проверка публикации V3/V4 — clean. Все **10 файлов / 342 110 B** прочитаны из точного опубликованного tree и побайтно совпали с проверенным пакетом; root независимо сверил сохранённые фактические bytes. [Отчёт, исходные квитанции и границы](https://github.com/applicate2628/mcp-local-hub/blob/1285ed13480f38726b0210dc5c53f40bbb461fc0/docs/qualification/install-scheduler-generation-20261123/native-autorun-off-20261129/README.md).

В default и `test_state_path_env` — **по 1 root / 1 package PASS**, 0 FAIL/SKIP. Новый тест создаёт отдельную QA-регистрацию, подтверждает Ready и точный XML, затем вызывает производственный `ProjectAutorunDisabled(false)`: настоящие Delete и Status, независимый ExportXML подтверждает типизированное отсутствие. Повторный OFF сохраняет отсутствие; cleanup также подтверждён. Два режима использовали разные QA-имена. Product actions не запускались.

Изменён один test-файл, **11 124 B**, SHA-256 `8290370748298c08d16e5edcc7c60e8278c62d607396f787bd8bb23225b9fc9a`; production не менялся. В fixture Run/Stop/Import/List запрещены, Delete разрешён только для собственного подтверждённого определения. Неопределённость и неподтверждённое удаление удерживают объект и исключают повторную попытку cleanup.

Исходные **3 кампании / 19 команд / 38 потоков — CLOSED**; native-run receipt `5ec20474a83a086a7881a441f3a318efb2992262d91b0280c22b3e26de56ea18`. Выполненный источник — сохранённый d602 + точный test overlay; связь с publication parent 23b5 подтверждена отдельной статической проверкой: отличаются только три документа Settings, все исходники/тесты/Go modules сохранены. Это не новый runtime-прогон на 1285. Карта 16 наблюдаемых входов не объявляется полным составом транзитивных build inputs.

Staging/commit: **14 команд PASS/CLOSED**, receipt `f39bbfa6492728503ab1d513f4d1ae8c41db498c57f9bafb095f9c505a8288a7`. Gate/push: **6 команд PASS/CLOSED**, receipt `37159c328667d68db0eb3a7128c35f1e2aec43f0899eb69b4f348f54d5bb6f0a`; рабочая копия после push чистая. SHA-256 полного readback-отчёта: `a99abb9c6c52b5e988c78421e1b1a00bc7a78e6e5900111870694dccb5240458`; опубликованного manifest: `987d9e3ea8329adeaafe55c2de9fff4a8ba5505cdad315c431fb8b8442e24e65`.

**Граница:** принят backend OFF на собственном native QA-имени. Полный установленный сценарий с сохранённой настройкой OFF, CLI/setup/watchdog, действиями и журналами Product, владением поколением и конкурентным writer остаётся открытым. Точная композиция текущего #660 + #669 проверяется отдельно; прежние Source52/464 не пересчитываются. Исходные рабочие копии, квитанции и восстановление сохранены. PR открыт, Draft; внешнее ревью следует после обязательной функциональной приёмки.
<!-- native-autorun-off-20261129:end -->

<!-- liveness-start-settings-20261129:start -->
## Семь настроек liveness: проверены и опубликованы — 29 ноября 2026

**Исправление опубликовано коммитом [`23b5e1ab983fbabb909f23dc60ec2d8c32563b82`](https://github.com/applicate2628/mcp-local-hub/commit/23b5e1ab983fbabb909f23dc60ec2d8c32563b82).** Parent `c38cb98f7567b0ca995c0e23539f51c90e3caa93`, tree `406d9faae45fb7c40e2dcfb80aa2356079f59ae5`. Неизменённая штатная native-проверка публикации V3/V4 — clean; обычный переход ветки c38 → 23b5. После отправки прочитаны **все 17 файлов / 899 814 B** и подтверждены точные размеры, SHA-256, Git blobs и прямое равенство проверенному пакету. [Отчёт, исходные свидетельства и границы](https://github.com/applicate2628/mcp-local-hub/blob/23b5e1ab983fbabb909f23dc60ec2d8c32563b82/docs/qualification/install-scheduler-generation-20261123/liveness-start-settings-20261129/README.md).

### Подтверждённый дефект и узкая правка

Сравнение liveness-определения пропускало семь прямых boolean-настроек: `RunOnlyIfIdle`, `RunOnlyIfNetworkAvailable`, `DisallowStartIfOnBatteries`, `StopIfGoingOnBatteries`, `StartWhenAvailable`, `AllowHardTerminate`, `AllowStartOnDemand`. Например, idle-only определение могло быть принято как неизменённое; пропуск явного `DisallowStartIfOnBatteries=false` скрывал противоположный default `true`.

Правка добавляет типизированные причины различия и сравнивает эти поля через существующий общий `taskXMLDefaults` Scheduler. Сохранены writer, транзакции, отказ от неподтверждённой замены, recovery snapshot и обработка обоих EndBoundary. Пять файлов overlay: две production-единицы, два новых test-файла и одна диагностическая строка в уже разрешённой native fixture.

### Результаты и точные границы

| Проверка | Результат |
| --- | --- |
| RED на старом production c38 + единственный API regression-файл | 2 root FAIL, 11 отрицательных subtest FAIL, 4 положительных PASS; Go exit 1 заранее ожидался и принят отдельным JSON-приёмником |
| GREEN default | 7 root / 30 subtest / 2 package PASS; FAIL/SKIP 0 |
| GREEN `test_state_path_env` | 7 root / 30 subtest / 2 package PASS; FAIL/SKIP 0 |
| Native default и tagged | По 1 root / 1 package PASS; Ready, create=1, export=3, повторный Ensure unchanged, cleanup подтвердил типизированное отсутствие каждой своей QA-регистрации |

Native прочитал `StartBoundary=2026-06-10T00:00:00`, интервал `PT1M`, days=1; Calendar/Logon/Settings Enabled дали пустые разобранные строки. Для новых настроек явно прочитаны `DisallowStartIfOnBatteries=false` и `StopIfGoingOnBatteries=true`; остальные пять строк пусты и приняты matcher через defaults. Пустая строка не объявляется явным false/true и сама не различает отсутствие и пустой элемент. Полные XML представлены сохранёнными размером/хешем и журналом fixture; выполнение Product action не проверялось, действие указывало на отсутствующий временный файл.

Свидетельства связывают **7 кампаний / 37 original commands / 74 потока** с закрытием исходных child/Job/readers/controllers. Первый подготовительный FAIL/CLOSED из-за ошибочного ожидаемого pin сохранён; исправлен только входной pin до staging. RED-контроллер имеет PASS/CLOSED как успешная приёмка заранее ожидаемого Go exit 1, а сами отрицательные тесты остаются FAIL. GREEN receipt: `02d7f7c4369ade8ac8986de46a681d46339ad6c3e4de474a507fa5882f6ce6eb`; native receipt: `682a8e9532720758287b285bd73c62f60a640527cb60ef238f6e1262cc07f52f`.

### Публикация и сохранность

Пакет сохраняет пять точных code postimages, узкое дополнение существующего owners-документа и 11 файлов свидетельств, включая manifest. Полный опубликованный `execution-receipt.json` — **627 439 B**; исходные original receipt/config/capture bytes сохранены, их хэши отделены от хэшей открыто обозначенной проекции. Все пять code postimages и пять исходных test JSONL после функциональной проверки остались неизменными. Полная область исполнения — c38 + эти пять postimages; она не объявляется новым прогоном после изменения документации.

Первая отправка неопубликованного `d602701f…` сохранена как **FAIL/CLOSED**, receipt `9637d0448b0c6e51569aa8296085ab5c9a0cd48b51f92eefbe3db69fe65aee0e`. Отдельная штатная диагностика установила одно срабатывание на экранированный иллюстративный Windows-путь во вложенном исходном capture; это не фактический домашний каталог. В представление добавлена явная роль `@ILLUSTRATIVE_WINDOWS_BINARY@`; изменены только три документа. Правила gate/policy и исходные данные не изменялись, исключение не добавлялось. Неопубликованный d602 сохранён отдельно; исправленный commit имеет прежний публичный parent c38. Повторять принятые функциональные тесты для этой правки представления не потребовалось.

Исправленная публикация: **6 команд PASS/CLOSED**, receipt `a24bfb5f7e86ecf9daec921d09e1f7fb82204604699e6181757448514b075d85`; рабочая копия после push чистая. Все **17 файлов** независимо прочитаны из точного GitHub tree, включая полный receipt и 8-байтовый `.gitattributes`. Root отдельно сверил сохранённые фактические bytes всех 17 файлов. SHA-256 отчёта readback: `a51fbeacfdd7a05d8df7f8b11f960677fba55fefd7b95a416ad23984863d6152`; опубликованного manifest: `0ddd59c84095cec24100f6157b6611b971314fcfacf75682bd2f757a25e22d6a`. Native-квитанции, исходные рабочие копии и данные восстановления сохранены; транспортная уборка этого пакета учитывается отдельно.

Прежние Source52/464 PASS сохраняют свою область. Нужны композиция актуальной пары #660+#669, полный установленный сценарий с autorun OFF, legacy cleanup, stop-by-port, dry-run, setup/watchdog, autostart/recovery, WeeklyRefreshSet, явные удаления, реальные действия/журналы и оставшиеся XML-ветви. Полная приёмка и внешнее ревью текущего кода остаются последующими этапами. PR открыт, Draft.
<!-- liveness-start-settings-20261129:end -->

<!-- liveness-expiry-20261129:start -->
## EndBoundary: исправлен приём ограниченных liveness-триггеров — 29 ноября 2026

**В обычном режиме и с `test_state_path_env`: 3 корневых и 9 подтестов PASS в каждом, без FAIL/SKIP.** Прежний comparator игнорировал `EndBoundary` у Calendar и Logon. Теперь конечный срок даёт типизированное расхождение: уже наблюдаемая регистрация сохраняется в recovery snapshot и получает replacement refusal; post-create drift сохраняет Created receipt и явный незавершённый rollback. Автоматический ремонт по имени не добавлен.

[Исправление и результаты](https://github.com/applicate2628/mcp-local-hub/blob/c38cb98f7567b0ca995c0e23539f51c90e3caa93/docs/qualification/install-scheduler-generation-20261123/liveness-expiry-20261129/README.md) · [исходные квитанции](https://github.com/applicate2628/mcp-local-hub/blob/c38cb98f7567b0ca995c0e23539f51c90e3caa93/docs/qualification/install-scheduler-generation-20261123/liveness-expiry-20261129/execution-receipt.json) · [применимость](https://github.com/applicate2628/mcp-local-hub/blob/c38cb98f7567b0ca995c0e23539f51c90e3caa93/docs/qualification/install-scheduler-generation-20261123/liveness-expiry-20261129/source-applicability.json).

На точном старом production новый regression получил один canonical PASS и восемь ожидаемых drift FAIL. Контроллер красного прогона остаётся **FAIL/CLOSED**: буквальная проверка `<nil>` не учитывала JSON-экранирование. Закрытый исходный capture принят по hash и декодированным событиям следующим controller; red не повторялся. Исправлены только два поля, две typed-причины и два сравнения; test postimage неизменен между red и green.

**Публикация:** [`c38cb98f7567b0ca995c0e23539f51c90e3caa93`](https://github.com/applicate2628/mcp-local-hub/commit/c38cb98f7567b0ca995c0e23539f51c90e3caa93), tree `ea65ad0aa12053d106ce59ad842f1f60d4eddd66`, parent `162b3ac43762cbee7438a74708a505153a6de286`. Неизменённый native gate PASS/CLOSED: 1 commit, 19 объектов, 11 новых blobs / 419455 B. Все **12 файлов / 419463 B** прочитаны обратно побайтно; size/SHA-256/Git blob соответствуют проверенному index. Восьмибайтный .gitattributes переиспользует существующий object.

**Завершение:** функциональные пять кампаний — 25 исходных команд / 50 потоков CLOSED. Publication staging 10/20 PASS/CLOSED, receipt `a55b01c3cb724ac2b6b36c4292484c3481c44c392e7cbb27950e89eb385cc9e5`; commit 6/12 — `ab8f23282dc1116eb3c7c34128e5e31d945d3da9c24c56293c54679fd219680b`; gate/push 4/8 — `59df90250ef67139a39b18b96e10706e491061bdc8ac7a9954ff6cfcb19f35be`. Disposition также PASS/CLOSED: 2 команды / 4 потока, receipt `3ad18838c958d352960a501dae82cb734e8b9881d81e953b738d669c0c974dea`. Три проверенных транспортных JSON (846228 B) перенесены в trash на том же компьютере; размеры/хеши совпали до и после, исходные пути отсутствуют. Единственные исходники, original receipts и активные кеши сохранены; trash не очищался. **Итого 47 команд / 94 потока**; original controllers reaped/captures closed. Отдельное закрытие внешней RDC shell не заявляется. Собственная проверка и независимое внутреннее review кода/пакета выполнены; внешнее review PR не запускалось.

**Границы:** API использует recording Scheduler и настоящие recovery-файлы. Исторические Source52/464, native roundtrip и owner-control сохраняют прежнюю область. Новый production ещё нужно включить в итоговую композицию #660 + #669. Полный matcher неизвестного XML, installed-name Product, действие/child readiness и install/upgrade/cancel/recovery остаются открытыми. Нижележащие результаты сохранены отдельно.
<!-- liveness-expiry-20261129:end -->

<!-- liveness-native-preparation-20261128:start -->
## Допуск запуска и сохранённый OFF — адресная приёмка 29 ноября 2026

**API: 2 root PASS в каждом режиме. CLI: 1 root и 2 subtest PASS в каждом режиме; FAIL/SKIP — 0.** Проверены сохранение уже допущенного исхода при контролируемом release failure, OFF через Stop/replay/Resume и две CLI consumer-ветви. Новый CLI тест использует готовый синтетический admitted outcome; системный отказ unlock и установленный lifecycle этим не квалифицированы.

[Результаты, команды и пределы](https://github.com/applicate2628/mcp-local-hub/blob/162b3ac43762cbee7438a74708a505153a6de286/docs/qualification/install-scheduler-generation-20261123/owner-control-20261129/README.md) · [пять исходных кампаний](https://github.com/applicate2628/mcp-local-hub/blob/162b3ac43762cbee7438a74708a505153a6de286/docs/qualification/install-scheduler-generation-20261123/owner-control-20261129/execution-receipt.json) · [привязки и исправление Source52](https://github.com/applicate2628/mcp-local-hub/blob/162b3ac43762cbee7438a74708a505153a6de286/docs/qualification/install-scheduler-generation-20261123/owner-control-20261129/source-applicability.json).

**Источник:** `49d2d8ad` плюс единственный новый CLI test (4922 B / `3a46f415…`). Production/dependencies неизменны. Saved Stop уже входил в Source52: точные старые production/test blobs подтверждены полной e66-описью и 9+1 заменами; счётчик 464 не увеличен, прежняя stopped/allowed матрица не повторялась.

**Публикация:** [`162b3ac43762cbee7438a74708a505153a6de286`](https://github.com/applicate2628/mcp-local-hub/commit/162b3ac43762cbee7438a74708a505153a6de286), tree `1a67bc9d6b943f09e3e9e5df09117526f448a268`. Native gate PASS/CLOSED; **13 файлов / 389585 B** прочитаны обратно с совпадением size/SHA-256/Git blob. Gate проверил 12 новых blob / 389577 B; восьмибайтный .gitattributes уже существовал как Git object.

**Завершение:** приёмка 25 команд / 50 потоков CLOSED; первый preflight сохранён FAIL/CLOSED (существующий read-only guard link). Подготовка публикации: index-v1 **FAIL/CLOSED**, 8/16, receipt `e260e99e3a463c6b1cc45285bfadbfa25fb79de3902ae3602323c7bf0c6aef9b`: ошибочная подача NUL-разделённого index и manifest без себя. Исправлены только входы неизменённого verifier; index-v2 PASS/CLOSED 6/12, `ce8eaa3effd6075181893cf5d4597d367cb8af0bd58116f0e36dc082091a1c3e`. Commit 6/12 PASS/CLOSED, `b3c8d29a195feb3b0d719233e6dbb94cb6b9f6806c632ee1e0262c33610a7e7a`; gate/push 4/8 PASS/CLOSED, `614228834f4892709ea1b2ad205b2520117ac854f8bb5b016fbbe5606485e470`. Итого до последующей disposition: **49/98**, original controller receiving подтверждён, отдельное закрытие RDC shell не заявлено.

<!-- ad-transport-disposition-20261129-v1 -->
**Disposition A/C:** после обоих readback три подтверждённых транспортных дубля (884295 B) перемещены в R-trash. Hash/size до и после совпали, исходные пути отсутствуют. Отдельные 2 команды / 4 потока PASS/CLOSED; receipt `a7c6350c3792eb14e20e71df80ca57b8db7d68265039da6e0addb7e553b624ee`. Активные рабочие копии, пригодные caches, исходные receipts и unique/UNKNOWN сохранены; trash не очищался.

Ниже сохранён предшествующий native liveness result.

## Liveness: разрешённый native roundtrip принят — 2 PASS

**29 ноября 2026, МСК.** Получены **2 корневых PASS, 0 FAIL, 0 SKIP**: обычный режим и `test_state_path_env`. В обоих случаях настоящий Scheduler создал собственную QA-задачу один раз; экспорт XML принят производственным сравнением, состояние — Ready, повторный resolved Ensure — Unchanged. Обе QA-задачи очищены; последующее чтение подтвердило типизированное отсутствие.

[Отчёт и пределы](https://github.com/applicate2628/mcp-local-hub/blob/162b3ac43762cbee7438a74708a505153a6de286/docs/qualification/install-scheduler-generation-20261123/liveness-native-20261129/README.md) · [первичные command/Job/IO receipts](https://github.com/applicate2628/mcp-local-hub/blob/49d2d8add91d3d57339b1f4dbe713c2e34f2c293/docs/qualification/install-scheduler-generation-20261123/liveness-native-20261129/execution-receipt.json) · [точные события](https://github.com/applicate2628/mcp-local-hub/blob/49d2d8add91d3d57339b1f4dbe713c2e34f2c293/docs/qualification/install-scheduler-generation-20261123/liveness-native-20261129/trace-summary.json) · [применимость исходников](https://github.com/applicate2628/mcp-local-hub/blob/49d2d8add91d3d57339b1f4dbe713c2e34f2c293/docs/qualification/install-scheduler-generation-20261123/liveness-native-20261129/source-applicability.json) · [привязки файлов](https://github.com/applicate2628/mcp-local-hub/blob/49d2d8add91d3d57339b1f4dbe713c2e34f2c293/docs/qualification/install-scheduler-generation-20261123/liveness-native-20261129/artifact-bindings.json).

| Режим | Root / package | Root elapsed | Регистраций / экспортов в Ensure | Cleanup |
| --- | --- | ---: | ---: | --- |
| Обычный | PASS / PASS | 9,44 с | 1 / 3 | Typed absence |
| `test_state_path_env` | PASS / PASS | 4,57 с | 1 / 3 | Typed absence |

Фактический календарь в обеих регистрациях: `StartBoundary=2026-06-10T00:00:00`, interval `PT1M`, days `1`. Calendar/Logon/Settings `Enabled` **опущены**, а не экспортированы как явное true/false. Ready наблюдалось отдельно. XML — по 1995 B; разные хэши относятся к разным QA-регистрациям, повторные байты внутри каждого режима совпали.

**Исполненный Source:** `04e6e16d36efb4c610e33733565528778087172a`, tree `7de39d4c04a4d94f2a0d89f36edd9f881410c66d`; Go `1.27.4 windows/amd64`; fixture 6426 B, SHA-256 `867eed75fb4c6fa0f4d94d9c6a096da0a15395752a92b9143b2d6486fe8e6d3b`. Независимое внутреннее review подтвердило события, cleanup, 12 исходных команд / 24 streams предварительной сверки и native run, закрытие исходных process/Job/readers и controller captures. Замечание об опущенном Enabled учтено.

**Публикация:** commit [`49d2d8add91d3d57339b1f4dbe713c2e34f2c293`](https://github.com/applicate2628/mcp-local-hub/commit/49d2d8add91d3d57339b1f4dbe713c2e34f2c293), tree `01ccab7ab995897b6b06cde13d6252dda61bd847`, parent `002fc1ea435ab08be77b25e26440ff9322a78743`. Неизменённый native gate — PASS/CLOSED; 1 commit, 8 новых blob objects / 187183 B. **Все 9 файлов / 187191 B** прочитаны обратно: размер, SHA-256 и Git blob совпали с проверенным index; идентичный ранее существовавший blob .gitattributes объясняет разницу 8/9. Изменения этого commit — только свидетельства и карта владельцев.

<details>
<summary>Исходные завершённые кампании публикации и сохранность</summary>

| Кампания | Commands / streams | Итог | SHA-256 исходного receipt |
| --- | ---: | --- | --- |
| Preflight | 6 / 12 | PASS/CLOSED | `f66afee3aab3293d39cf00820515509e7fc34ff58febff4fbb165aff53dbfef3` |
| Native run | 6 / 12 | PASS/CLOSED | `760ae38e6f609f2584c1c866606b3b3bf88a7e7781448a65df39cde91f8d689b` |
| Подготовка актуальной ветки | 8 / 16 | PASS/CLOSED | `c91fe3b04f4b780aa6b9a11b8c0b9ebe17c793db05ae80d6a35b1def532012a3` |
| Staging и точный index | 8 / 16 | PASS/CLOSED | `47c644fdf4614fcdadf9ba879a8a29201d0b5f8704dd3e0d0d1519483b7b7fe9` |
| Commit | 5 / 10 | PASS/CLOSED | `7a3d676bdd92f505f4669c7f3ffddd9cd9eabc4f0d01c1f81962358b6a317f60` |
| Native gate / push | 5 / 10 | PASS/CLOSED | `ed289830840174c0c181b1af1596bf4b0a1b0d445b35535dc7a4c6abfe7a119d` |
| Trash disposition | 2 / 4 | PASS/CLOSED | `ea916f6fcca42ddb4e995048ca36d4d3aa42896c81aceec3e5fe3a209a6908ce` |

Всего текущего продолжения: **40 commands / 80 streams**, исходное завершение принято. Для gate parent: exit 0, original_controller_reaped=true, controller_capture_handles_closed=true, 10.675086300005205 с. «Нет RDC-сессии» доказательством закрытия не использовалось; отдельная квалификация внешней RDC shell не заявлена.

Проверенная ненужная транспортная копия `a660-native-result-payload-20261129-v1.json` перемещена в `@TRASH@`: 225852 B, SHA-256 `015a9e7dfcf4c7c2f6f5b4a406db68058234faf3affae92beb6386471a1ef844`. Активная рабочая копия, пригодный module cache, исходные receipts и уникальные/UNKNOWN данные сохранены. Trash не очищался.
</details>

Статическая сверка до `002fc1ea` подтвердила неизменность fixture, liveness API, всего Scheduler и непосредственного пути его команд. Она сохраняет **компонентную применимость**, не полный native PASS нового head. CLI-пути через `AdmitGUIAutomaticStart` и saved Stop уже присутствовали в Source52; регистрационный QA их не исполнял. Новая адресная API/CLI-приёмка указана выше.

**Остаток A:** публичный установленный Ensure с независимым Product, выполнение action и logon/recovery; полный matcher неизвестных XML-полей; итоговая пара #660+#669, legacy cleanup, port stop, dry-run, setup/watchdog, StrictMode/autostart/recovery, WeeklyRefreshSet, явные удаления, autorun OFF и отдельно разрешённый установленный lifecycle. Прежние 464 адресных PASS Source52, native autostart и getter-only установленной задачи сохраняют собственные границы. Историческая подготовка сохраняет свои 2 SKIP и первоначальный offline-dependency FAIL/CLOSED; полный A открыт.
<!-- liveness-native-preparation-20261128:end -->

<!-- installed-liveness-observation-20261128:start -->
## Установленный liveness: календарь наблюдён, полный A остаётся открытым

28 ноября 2026, 16:13:48 МСК: собственный наблюдатель дважды прочитал установленное задание через Windows Task Scheduler. Фактические значения: Calendar `StartBoundary=2026-06-10T00:00:00`; Calendar/Logon/Settings `Enabled` отсутствуют в XML и имеют эффективное `true`; Registered Enabled=true, State=3 (Ready), interval=PT1M, days=1. XML и Registered Enabled совпали в двух чтениях. Все три COM-объекта освобождены; исходные процессы и читатели CLOSED.

Наблюдатель не изменял регистрацию. Полный matcher, Create/export/Ensure, logon, Product identity и установленный lifecycle этим getter-наблюдением не приняты. 464 адресных PASS и отдельный liveness/setup PASS сохраняют прежние области.

[Точный отчёт и первичные файлы](https://github.com/applicate2628/mcp-local-hub/blob/8204d3400cbfde401850d3acd3479fb8b1450fd3/docs/qualification/install-scheduler-generation-20261123/installed-liveness-20261128/README.md) · [исправленная опись оставшихся владельцев](https://github.com/applicate2628/mcp-local-hub/blob/8204d3400cbfde401850d3acd3479fb8b1450fd3/docs/qualification/install-scheduler-generation-20261123/remaining-scheduler-owners.md).

Устаревшая строка про разрушительный Ensure/Restore исправлена по текущему коду. Действующий setup по-прежнему завершается с кодом 12 при ошибке liveness, до watchdog/EventLog. Изменения этого коммита — свидетельства и документация; новая производственная логика и повторный общий прогон не добавлялись.

Коммит `8204d3400cbfde401850d3acd3479fb8b1450fd3` опубликован через штатный native publication gate: clean, один коммит, восемь blobs. Все восемь файлов прочитаны обратно с совпадением Git blob IDs. Внутренний независимый review принят; внешнее квотное ревью остаётся отдельным остатком. PR открыт как Draft, слияния нет.
<!-- installed-liveness-observation-20261128:end -->
