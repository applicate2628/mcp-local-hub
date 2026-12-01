# Семь условий запуска liveness: точные RED/GREEN и native-наблюдения

**29 ноября 2026 года.** На основе `c38cb98f7567b0ca995c0e23539f51c90e3caa93` исправлен подтверждённый пропуск семи прямых boolean-полей `Settings` в сравнении определения liveness-задачи. Отрицательный контроль воспроизвёл дефект; точный пятифайловый overlay прошёл адресную проверку в обычном и `test_state_path_env` режимах. Отдельно успешно получены два настоящих Windows Task Scheduler roundtrip собственных QA-регистраций и их cleanup. Полная приёмка установленного Product и всей композиции остаётся открытой. [1–4]

## Содержание

1. [Причина и исправление](#1-причина-и-исправление)
2. [Проверенный Source](#2-проверенный-source)
3. [Отрицательный контроль и адресный GREEN](#3-отрицательный-контроль-и-адресный-green)
4. [Настоящий native roundtrip](#4-настоящий-native-roundtrip)
5. [Исходные процессы, входы и представление свидетельств](#5-исходные-процессы-входы-и-представление-свидетельств) · [5.1. Поправка иллюстративного пути](#51-явная-проекция-иллюстративного-windows-пути)
6. [Применимость и остаток](#6-применимость-и-остаток)
7. [Источники](#7-источники)

## 1. Причина и исправление

`livenessTaskDifference` ранее проверял principal, календарный и logon-триггеры, действие и часть `Settings`, но не семь полей таблицы 1. Поэтому существующее определение с изменёнными ограничениями idle/network/battery либо политикой запуска/останова могло получить результат «без изменений». Неподходящий post-create readback также мог остаться незамеченным. Точный отрицательный контроль в §3 получил оба результата. [1, 3]

Минимальная правка добавляет семь строковых полей parser и соответствующие типизированные значения `LivenessTaskDifferenceField`. Сравнение каждого поля вызывает `scheduler.TaskSettingBooleanEquivalent`, который использует уже существующую общую таблицу `taskXMLDefaults`. Новая параллельная таблица defaults не вводится; writer `BuildLivenessXML` не изменён. [1, 2]

**Таблица 1. Сравниваемые поля и значения действующего writer/defaults.** Пустое поле в writer интерпретируется сравнением через указанное значение по умолчанию; это правило кода, отдельно от наблюдения native XML в таблице 4.

| Поле `Settings` | Writer | Общий default | Ожидаемое эффективное значение |
|---|---|---|---|
| `RunOnlyIfIdle` | `false` | `false` | `false` |
| `RunOnlyIfNetworkAvailable` | Поле не задаётся | `false` | `false` |
| `DisallowStartIfOnBatteries` | `false` | `true` | `false` |
| `StopIfGoingOnBatteries` | Поле не задаётся | `true` | `true` |
| `StartWhenAvailable` | Поле не задаётся | `false` | `false` |
| `AllowHardTerminate` | Поле не задаётся | `true` | `true` |
| `AllowStartOnDemand` | `true` | `true` | `true` |

Helper обрезает окружающие пробелы, принимает `true`/`1` и `false`/`0`, а пустую строку сопоставляет с общим default. Неизвестное, не-boolean или вложенное поле и недопустимое написание (`FALSE`, `off`) дают отказ, в том числе при равных недопустимых строках. Вложенные `IdleSettings` находятся вне контракта helper. Это не проверка соответствия всего XML схеме. [2]

Путь изменения регистрации сохранён. При уже наблюдаемом отличии XML удерживается, возвращаются типизированная причина и `ErrSchedulerReplacementUnowned`; импорт и удаление не выполняются. При отличии после собственного создания сохраняются `LivenessTaskCreated`, стадия `semantic-drift` и ошибка незавершённого rollback. Receipt не даёт права удалить или перезаписать текущую регистрацию по имени. Проверки обоих `EndBoundary` остаются на месте. [1, 3]

## 2. Проверенный Source

Основа — commit `c38cb98f7567b0ca995c0e23539f51c90e3caa93`, tree `ea65ad0aa12053d106ce59ad842f1f60d4eddd66`. Квалификация относится **к этой основе плюс точные пять postimage таблицы 2**. Это не утверждение о полном публичном head, последней паре #660+#669 или Source52. Полные SHA-256, Git blob ID, публичные preimage и фактические карты входов приведены в [source-applicability.json](source-applicability.json). [4]

**Таблица 2. Единственный кодовый overlay.**

| Путь | Байты | SHA-256 postimage |
|---|---:|---|
| `internal/api/liveness_task.go` | 26739 | `083384f42927b6897383ce57f178414c666f24376ab9bcb09fe94ee63657ca75` |
| `internal/scheduler/task_xml_match.go` | 10485 | `e0b67e407a094958ad2f5fc9944ab1d1362ba7263f5b3ce41dfe8616de1e22c5` |
| `internal/api/liveness_task_settings_test.go` | 6047 | `c1b7b1c951e535d9ae97a76a181d8413ff5f2fc7fdee9c9a5ceb01d26b4ba0b0` |
| `internal/scheduler/task_xml_setting_boolean_test.go` | 703 | `db3786b4dc6bc5242d304939d4c71b18f49bfc0b2aa2dd6e2f15f8f02ed237b2` |
| `internal/api/liveness_task_native_windows_test.go` | 6887 | `2abf7cfad12d1d6e3d5023c32e01e4410e4dbedf4e8a95b70368af535b620e05` |

Последний файл отличается от c38 **ровно одной добавленной строкой `Logf`** для семи фактически разобранных `Settings`; управляющий поток fixture не менялся. Два новых test-файла отсутствовали в базовой версии. `go.mod`, `go.sum` и writer `scheduler_liveness_xml.go` совпали во всех наблюдаемых картах. Для API production сохранён настоящий переход форматирования: staged SHA `797b2988…` после `gofmt` стал квалифицированным `083384f4…`; исходная промежуточная версия не подменяется финальной. [4, 5]

## 3. Отрицательный контроль и адресный GREEN

RED исполнил два новых API-корня на неизменённом production c38 с единственным новым API test-файлом. Получены **2 root FAIL, 11 отрицательных subtest FAIL и 4 положительных subtest PASS**, один package FAIL, Go exit 1. Контроллер заранее ожидал exit 1, затем отдельно разобрал закрытый JSONL и получил `EXPECTED_REGRESSION_CONFIRMED`: его собственный результат **PASS/CLOSED**. Дефект не считается успешным тестом; успешным был заранее заданный отрицательный контроль. Повтор RED не выполнялся. [3, 5]

GREEN включил семь точных корней:

- `TestLivenessTaskDifferenceLaunchSettings`;
- `TestEnsureLivenessTaskResolved_RetainsLaunchSettingsDrift`;
- `TestLivenessTaskDifferenceNativeDefaultsAndIdentityMatrix`;
- `TestEnsureLivenessTaskResolved_AcceptsNativeDefaultOmissionsAndIsIdempotent`;
- `TestEnsureLivenessTaskResolved_RetainsStrictOppositeReadback`;
- `TestEnsureLivenessTaskResolved_RejectsTriggerEndBoundaries`;
- `TestTaskSettingBooleanEquivalentRejectsUnsupportedInputs`.

**Таблица 3. Терминальные результаты, посчитанные из точных JSONL.** Корни, подтесты и package events указаны раздельно; они не суммируются как независимые сценарии.

| Проход | Корни | Подтесты | Пакеты | FAIL/SKIP в GREEN |
|---|---|---|---|---|
| RED default | 2 FAIL | 11 FAIL + 4 PASS | 1 FAIL | Не применяется |
| GREEN default | 7 PASS | 30 PASS | 2 PASS | 0 / 0 |
| GREEN `test_state_path_env` | 7 PASS | 30 PASS | 2 PASS | 0 / 0 |

В каждом GREEN-файле 156 JSON-событий. Полные argv, точный regex выбора, среды и сроки находятся в `campaigns.green.config` [5]. Обе команды сохраняют `-count=1 -p=1 -parallel=1 -timeout 5m`, пакеты `./internal/api ./internal/scheduler` и внешний срок 360 с. Фактический интервал GREEN-контроллера — 108.2205598 с; это не время одного теста.

`native-materialized-defaults` — **синтетическая строковая XML-фикстура**: она добавляет четыре явно заданных значения `0`/`1`. Имя не превращает её в наблюдение Windows. Настоящие наблюдения получены отдельным проходом §4. Варианты observed-idle и post-create battery-default отдельно проверяют цепочки ошибок, сохранение точного XML и отсутствие повторных destructive операций. [3]

## 4. Настоящий native roundtrip

`TestEnsureLivenessTaskResolved_NativeXMLRoundTrip` выполнен один раз в каждом режиме на Windows, с отдельным разрешённым QA-именем. Production XML передавался в настоящий `CreateXMLIfAbsent`; затем получены `ExportXML`, точное имя в состоянии Ready, повторный resolved Ensure без создания и побайтовое равенство повторного XML. У каждой регистрации подтверждено типизированное отсутствие после разрешённого QA-cleanup. Это **2 root PASS и 2 package PASS, без FAIL/SKIP**. [6]

Использованы `MCPHUB_TARGET_LIVENESS_QA=1` и настоящий Scheduler; `MCPHUB_E2E_SCHEDULER` не равен `none`. Fixture подставляет только собственное случайное QA-имя. Действие указывает на намеренно отсутствующий временный `mcphub.exe`; `Run` не вызывается. Удаление выполняет отдельно разрешённый QA cleanup, а не product rollback. Имя, случайность и равенство XML не объявлены доказательством владения поколением регистрации. [6]

**Таблица 4. Строки, реально полученные parser из обоих native readback.** `""` означает пустую разобранную строку. Она не означает явное `false` и сама по себе не различает отсутствующий и пустой XML-элемент.

| Поле | default | tagged | Эффективное значение при применении общей таблицы |
|---|---|---|---|
| `RunOnlyIfIdle` | `""` | `""` | `false` |
| `RunOnlyIfNetworkAvailable` | `""` | `""` | `false` |
| `DisallowStartIfOnBatteries` | `"false"` | `"false"` | `false` |
| `StopIfGoingOnBatteries` | `"true"` | `"true"` | `true` |
| `StartWhenAvailable` | `""` | `""` | `false` |
| `AllowHardTerminate` | `""` | `""` | `true` |
| `AllowStartOnDemand` | `""` | `""` | `true` |

В обоих проходах календарь содержит `StartBoundary="2026-06-10T00:00:00"`, интервал `PT1M` и `days="1"`. Calendar/Logon/Settings Enabled разобраны как `""`; это не наблюдение явно записанного `true`. Сообщено `create=1; export=3; state=Ready`. Последний столбец таблицы 4 — интерпретация кода, не дополнительные native-измерения. [2, 6]

Каждый экспорт имеет 2015 байт. SHA-256 default: `55072750c91dab8670338ec3d00f161a97f5a92f5e049176436bbd74f64ecb95`; tagged: `ce331f55de6ba043b7114b51c12d748ecb3c54550a5d7c1ddcf19c56b1315c12`. Это hashes полных XML, вычисленные fixture; пакет сохраняет исходные строки журналов, а не публикует сами XML. Равенство экспортов разных QA-регистраций не заявляется. Native-контроллер завершился за 84.9687439 с. [6]

## 5. Исходные процессы, входы и представление свидетельств

**Таблица 5. Семь исходных кампаний и их физическое завершение.**

| Кампания в execution receipt | Команды / output streams | Результат |
|---|---:|---|
| `teststage_pin_fail` | 2 / 4 | FAIL/CLOSED до staging |
| `teststage` | 7 / 14 | PASS/CLOSED |
| `red` | 3 / 6 | PASS/CLOSED; ожидаемый Go exit 1 |
| `prodstage` | 7 / 14 | PASS/CLOSED |
| `native_log_stage` | 5 / 10 | PASS/CLOSED |
| `green` | 6 / 12 | PASS/CLOSED |
| `native` | 7 / 14 | PASS/CLOSED |
| Итого | **37 / 74** | Все исходные command owners и readers закрыты |

Первый staging-контроллер сохранил FAIL: локальный argv проверки ожидал неверный SHA `4f33f83d…` для `internal/scheduler/task_xml_match.go`; реально прочитанный c38-файл имеет `61bff24e…`. Проверка отказала до команды изменения исходников. Следующий config исправил этот pin и имя нового run; старый FAIL/CLOSED не переименован в PASS. Это не продуктовый test FAIL. [5]

Для каждой из 37 исходных команд проверены actual exit code, получение original child, `active_zero`, закрытые Job/process handles, отсутствие deadline exceedance, EOF, завершение и join исходных readers, закрытие pipe/capture и lifecycle CLOSED. Семь root receiving подтверждают получение своих исходных контроллеров и закрытие их captures. Самостоятельного дополнительного доказательства закрытия оболочки RDC этот пакет не заявляет. [5]

Каждая исходная receipt восстановлена из текстового чтения до **единственного** совпадения с SHA-256, удержанным root receiving. Аналогично восстановлены все config по `config_sha256` и все 74 capture по SHA/длине исходной receipt. Допустимые варианты восстановления меняли только представление LF/CRLF и наличие завершающего LF; угаданные содержательные байты не добавлялись. До projection проверены полный JSON, карта command→capture, фактические карты входов и намеренные переходы staging/formatting. [4, 5]

`execution-receipt.json` — **семантическая role-проекция**: полные configs, команды, receipts, controller metadata и все capture texts сохранены, но конкретные машинные префиксы и один явно описанный иллюстративный Windows-путь в строках/ключах заменены именованными ролями (поправка в §5.1). Original byte counts и SHA-256 относятся к исходным байтам; они не являются hashes проекции. Пять test JSONL включены в пакет точными исходными UTF-8/LF-байтами без такой замены. `artifact-bindings.json` связывает файлы пакета; свой собственный hash manifest не включает. [5, 7]

Подготовлен точный payload для неизменённого `stage_reviewed_data_20261128_v1.py`, SHA-256 `27793a50a717597a8f83d49105653df958d95a93c28be8ae3d0a8f92f5778ced`. Его контракт повторно вычисляет role-проекцию из `original_receipt` и `replacements`, сравнивает JSON, проверяет точные preimage и новые пути и после записи читает байты обратно. Первоначальный пакет прошёл отдельные staging и commit; его неуспешный publication gate и последующая поправка представления зафиксированы в §5.1. Успех publication gate и GitHub readback поправленного commit должен подтверждаться отдельными результатами. Автор пакета не запускал native-процессы и не писал на удалённый компьютер. [7]

### 5.1. Явная проекция иллюстративного Windows-пути

Первоначальный неопубликованный кандидат `d602701fd9c3bd1c795041408e901619f5870cda`, tree `4acd1a9cdf9f7c7ba5bfbd3e5b70c05dc7aaca00`, основан на `c38cb98f7567b0ca995c0e23539f51c90e3caa93`. Его публикационный gate завершился **FAIL/CLOSED** с сообщением `PGG-SCAN-FINDING` на стадии `range-coverage`. Отдельная диагностика с действующей policy затем завершилась **PASS/CLOSED** для двух команд при exit code самого scanner, равном 1, и показала одно наблюдаемое замечание `PS-FINDING-CONTENT`, kind `history-blob`, class `machine-path`, строка 5038 файла `execution-receipt.json`; сопоставление с оригиналом определило сериализованный иллюстративный путь, описанный ниже. Неуспешный gate сохранён; успешное получение диагностических команд не является разрешением на публикацию. Квитанции приведены в таблице 6.

**Таблица 6. Привязки неуспешного gate и отдельной диагностики.**

| Свидетельство | SHA-256 исходной квитанции |
|---|---|
| Publication gate: 4 команды, FAIL/CLOSED | `9637d0448b0c6e51569aa8296085ab5c9a0cd48b51f92eefbe3db69fe65aee0e` |
| Отдельная диагностика: 2 команды PASS/CLOSED; scanner exit 1 | `a383943b2b227e4930acb342d10e3f8c1db03706c179a4ec8d3d1211c2d407c3` |

Замечание относится к `campaigns.prodstage.captures[8].text`: stdout команды с нулевым индексом 4. Исходный capture содержит **47 528 байт**, SHA-256 `b75710bccff42aa78326e2aee1c9e38c9e11a853311584f380f329d915ac213d`. Разбор содержащегося в нём JSON показывает существующий комментарий строки 35 `internal/api/liveness_task.go`: Windows-путь является примером с символом многоточия U+2026 в позиции имени пользователя. Это иллюстративный путь из исходника, а не фактический домашний каталог. На внешнем сериализованном слое Unicode escape этого символа был прочитан проверкой как текст имени пользователя.

Дополнительная именованная роль `@ILLUSTRATIVE_WINDOWS_BINARY@` обозначает **весь этот иллюстративный путь к исполняемому файлу**. К прежним 36 точным заменам добавлена одна точная замена 34-байтового сериализованного фрагмента; SHA-256 её исходного фрагмента — `4d8303c46402a2e19907e5ae0bd5ae4d49f99f7ca376108fa09e752c0a28f2ea`. Она выполнена один раз, только в указанном capture text, тем же рекурсивным literal-substitution контрактом. Фактический исходный фрагмент и порядок замен остаются в локальном transport payload, а роль, контрольная сумма и число замен опубликованы в [artifact-bindings.json](artifact-bindings.json). Выбор роли явно меняет семантическую проекцию; дополнительное Unicode-кодирование не применяется.

Исходный `original_receipt`, исходные captures и их контрольные суммы сохранены. Подготовленный для публикации capture text является проекцией, поэтому исходный hash выше описывает сохранённый оригинал, а не заменённый текст. Все **пять production/test-файлов таблицы 2**, пять исходных test JSONL и остальные файлы пакета сохранены побайтово. Поправка затрагивает только `execution-receipt.json`, этот README и `artifact-bindings.json`. Код policy/gate, канонический stager и их правила не изменены; исключение для пути не добавлено. Выполнена локальная проверка проекции из оригинала с прежними ролями и одной новой ролью; product/native-тесты повторно не запускались. Эта поправка сама по себе не подтверждает успешный повторный gate, публикацию или GitHub readback. [5, 7]

## 6. Применимость и остаток

Полученный результат закрывает конкретный пропуск семи `Settings`, адресные условия обоих transaction outcomes и native-совместимость показанного QA-маршрута. Source52 `52a2d9ef57b7c372b9fa149adf062ad7e503b22d` и его исторические 464 PASS сохраняют собственную область; новая правка туда не включена автоматически. Предыдущие EndBoundary RED/FAIL и остальные исторические FAIL/UNKNOWN не пересматриваются. Текущий EndBoundary regression отдельно прошёл в обоих GREEN. [3–5]

Остаются: публичный вызов с установленным каноническим именем и независимым Product, настоящее выполнение действия и logon, полные setup/install/update/cancel/recovery, внешние писатели и generation authority. Не заявлены полный matcher неизвестных/дублированных XML-полей, nested IdleSettings, все API/CLI-тесты, полный текущий #660+#669 либо готовность к merge. Общий маршрут ведётся существующим #664; здесь изменяется только узкий владелец #660 и его [оставшиеся границы](../remaining-scheduler-owners.md). [4]

Источник изменения — основной исполнитель. Отдельный A reviewer сообщил PASS по точной production/test-дельте и одной native log-строке; автор этого пакета независимо восстановил и сверил оригиналы, публичные preimage, исходники и события. Root должен отдельно принять сам пакет перед staging. Внешнее квотное ревью, фактическая идентичность модели и семейное разнообразие не заявлены. [4]

## 7. Источники

1. [Текущий API parser, matcher и transaction owner](../../../../internal/api/liveness_task.go); [точный базовый c38-файл](https://github.com/applicate2628/mcp-local-hub/blob/c38cb98f7567b0ca995c0e23539f51c90e3caa93/internal/api/liveness_task.go).
2. [Общая таблица defaults и helper](../../../../internal/scheduler/task_xml_match.go), [неизменённый writer](../../../../internal/scheduler/scheduler_liveness_xml.go), [контрактные helper-тесты](../../../../internal/scheduler/task_xml_setting_boolean_test.go). Ссылки на документацию Microsoft сохранены у таблицы defaults в коде.
3. [Два API regression-корня](../../../../internal/api/liveness_task_settings_test.go), [RED JSONL](red-default.jsonl), [GREEN default](api-scheduler-default.jsonl), [GREEN tagged](api-scheduler-tagged.jsonl), [машинная сводка событий](trace-summary.json).
4. [Идентичность Source, карты и применимость](source-applicability.json).
5. [Полные проектированные configs/receipts/captures и исходные hashes](execution-receipt.json).
6. [Native fixture](../../../../internal/api/liveness_task_native_windows_test.go), [native default JSONL](native-default.jsonl), [native tagged JSONL](native-tagged.jsonl), раздел `native_observations` в [сводке](trace-summary.json).
7. [Опись и преобразование публикационных файлов](artifact-bindings.json).

API — программный интерфейс; QA — проверка качества; JSONL — последовательность JSON-объектов по одному на строку; SHA-256 — контрольная сумма байтов; EOF — конец потока. PASS/FAIL описывают исход проверки, CLOSED — физическое получение и закрытие исходных ресурсов; одно не подменяет другое.
