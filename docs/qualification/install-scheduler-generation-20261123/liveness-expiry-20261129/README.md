# Liveness: отказ для конечного срока Calendar и Logon

**29 ноября 2026 года: исправлен подтверждённый пропуск `EndBoundary`; в каждом из двух режимов получены 3 корня и 9 подтестов PASS, без FAIL/SKIP.** Красный прогон на прежнем production воспроизвёл восемь ошибочно принятых определений. Его исходный контроллер остаётся FAIL/CLOSED; точный вывод принят после декодирования JSON без повторения теста. Приняты закрытыми 25 исходных команд и 50 потоков вывода пяти кампаний.

Исправление возвращает безопасный типизированный отказ и сохраняет наблюдаемый XML. Автоматический ремонт регистрации по имени не добавлен.

## Содержание

- [1. Источник и изменение](#1-источник-и-изменение)
- [2. Контракт и фактические исходы](#2-контракт-и-фактические-исходы)
- [3. Красный прогон и его приёмка](#3-красный-прогон-и-его-приёмка)
- [4. Зелёные результаты и воспроизведение](#4-зелёные-результаты-и-воспроизведение)
- [5. Приёмка исходных ресурсов](#5-приёмка-исходных-ресурсов)
- [6. Проверки, Source52 и остаток](#6-проверки-source52-и-остаток)
- [7. Свидетельства и источники](#7-свидетельства-и-источники)

## 1. Источник и изменение

Основа — #660 commit `162b3ac43762cbee7438a74708a505153a6de286`, tree `1a67bc9d6b943f09e3e9e5df09117526f448a268`. На этой основе сначала добавлен только новый тест. Затем изменён только `internal/api/liveness_task.go`; тестовые байты между red и обоими green не менялись.

**Таблица 1. Точные исходные и исполненные файлы.**

| Объект | Размер | Git blob | SHA-256 |
| --- | ---: | --- | --- |
| Прежний `liveness_task.go` | 23493 B | `6c852d6eb172b51708f2d5618163b8ebc4138ff2` | `7423c2a7fa8e20b117a5db72349e7840fa7adcbdc396ee26adf9caa5c0d09d61` |
| Исправленный `liveness_task.go` | 24035 B | `bda92fe67a669538d7f24465c35892b94c62b601` | `c011726c19c2288fb456b1ccf8a7bbd46ea7003caf7bcc1a1586d3d897e1758b` |
| Новый `liveness_task_end_boundary_test.go` | 4532 B | `d8f3235ad99b9c945a2f81c47bbc75aae97dc9b1` | `9965896712b729b4e649ab41a8acc71ead0b1584481cd15a113a768204c591bd` |

Native gofmt не изменил оба postimage. `git diff --check` прошёл. Перед изменением production подтверждён чистый tracked source; после green status содержит ровно изменённый production-файл и новый test-файл. Все четыре input maps зелёной кампании совпадают. Exact final diff/status связаны с capture SHA-256 в [source-applicability](source-applicability.json).

Канонический `BuildLivenessXML` создаёт `CalendarTrigger` и `LogonTrigger` без срока окончания. `EndBoundary` — общая граница деактивации триггера; после неё он не запускает задачу [1, 2]. Прежние структуры XML не читали это поле и comparator мог принять ограниченное определение за каноническое. Правка добавляет по одному полю, типизированной причине и сравнению для обоих фактических триггеров. `BootTrigger` в канонический writer не входит.

Поле сравнивается с ожидаемым определением, без вычисления текущей даты. Поэтому будущий конечный срок также отличается от бессрочного расписания. Полная проверка произвольного XML этой правкой не реализована.

## 2. Контракт и фактические исходы

**Таблица 2. Новый root `TestEnsureLivenessTaskResolved_RejectsTriggerEndBoundaries`: девять leaf-подтестов.**

| Вход и фаза | Подтверждённый исход после правки |
| --- | --- |
| Канонический XML без EndBoundary, уже наблюдаемая задача | `Unchanged`; ноль Create/Import/Delete; исходные XML-байты сохранены |
| Calendar, прошедший либо будущий EndBoundary, наблюдаемая задача | `trigger.calendar.end_boundary` + replacement refusal; пустой receipt; ноль мутаций; точный snapshot |
| Logon, прошедший либо будущий EndBoundary, наблюдаемая задача | `trigger.logon.end_boundary` + replacement refusal; тот же контракт удержания |
| Те же четыре ограниченных определения в post-create readback | Receipt `Created`; typed `semantic-drift`; rollback conflict и replacement refusal; ровно одно первоначальное создание, ноль Import/Delete/replay; точный snapshot |

Фиксированные даты — `2026-06-11T00:00:00` и `2099-06-11T00:00:00`. Их отношение к дате кампании различается, но алгоритм не использует часы. `readInstallRecoverySnapshot` проверяет единственный recovery-файл, имя задачи, точные XML-байты, SHA-256 и UTC timestamp; новый assert также проверяет, что возвращённый `SnapshotPath` указывает именно на этот файл.

Использован существующий recording Scheduler, то есть подставная реализация интерфейса, и настоящий временный recovery-файл. Кейсы последовательны и имеют отдельные state roots. Real Scheduler, установленная задача и Product не запускаются. Это подтверждение API-решения и передачи результата, не наблюдение фактического календарного срабатывания.

## 3. Красный прогон и его приёмка

На прежнем production с новым test-only overlay получены:

- один PASS для канонического определения;
- восемь FAIL для четырёх ограниченных определений в двух фазах;
- один root FAIL, один package FAIL и exit code 1;
- ровно одна ожидаемая диагностика `bounded definition error=<nil>` в каждом из восьми отказов.

Это воспроизводит дефект: comparator не обнаружил добавленный срок окончания. Package elapsed — 2,696 с; исходная native command — 40,2049425 с.

Отдельно от результата теста, исходный контроллер сохранил **FAIL/CLOSED**. Его `stdout_contains` искал буквальное `<nil>` в JSONL; `go test -json` записал его как `\u003cnil\u003e`. Проверка завершилась до запланированных последующих проверок чистоты source этой кампании. Ошибка контроллера не переименована в PASS.

Первый рабочий шаг следующей кампании `prodstage` проверил original receipt SHA-256, исходный закрытый controller, закрытую test-command, exact capture SHA-256, все девять terminal events и восемь диагностик после JSON-декодирования. Следующая команда подтвердила чистый tracked source до изменения production. Новый тест не повторялся для получения red. Исходные ошибка, exit code, capture и closure сохранены в [execution-receipt](execution-receipt.json) и [red-default.jsonl](red-default.jsonl).

## 4. Зелёные результаты и воспроизведение

После минимальной правки в каждом режиме выполнены новый regression и два смежных root:

- `TestLivenessTaskDifferenceNativeDefaultsAndIdentityMatrix`;
- `TestEnsureLivenessTaskResolved_AcceptsNativeDefaultOmissionsAndIsIdempotent`.

Эти два root выбраны для изменённого comparator: они проверяют сохранение ранее допустимых defaults/identity и идемпотентность при опущенных нативных значениях. Общая историческая матрица не повторялась.

**Таблица 3. Исполненные результаты.**

| Режим | Root PASS | Subtest PASS | FAIL / SKIP | Package elapsed | Native command elapsed |
| --- | ---: | ---: | ---: | ---: | ---: |
| Default | 3 | 9 | 0 / 0 | 10,870 с | 73,0612392 с |
| `test_state_path_env` | 3 | 9 | 0 / 0 | 1,015 с | 53,2820025 с |

Package PASS не прибавляется к числу корней. Native command включает сборку; интервалы не являются benchmark. Три точных stdout JSONL связаны с исходными captures; stderr всех трёх тестовых команд пуст.

```text
go test -json -count=1 -p=1 -parallel=1 -timeout 5m -run ^TestEnsureLivenessTaskResolved_RejectsTriggerEndBoundaries$ ./internal/api
go test -json -count=1 -p=1 -parallel=1 -timeout 5m -run ^(TestEnsureLivenessTaskResolved_RejectsTriggerEndBoundaries|TestLivenessTaskDifferenceNativeDefaultsAndIdentityMatrix|TestEnsureLivenessTaskResolved_AcceptsNativeDefaultOmissionsAndIsIdempotent)$ ./internal/api
go test -tags=test_state_path_env -json -count=1 -p=1 -parallel=1 -timeout 5m -run ^(TestEnsureLivenessTaskResolved_RejectsTriggerEndBoundaries|TestLivenessTaskDifferenceNativeDefaultsAndIdentityMatrix|TestEnsureLivenessTaskResolved_AcceptsNativeDefaultOmissionsAndIsIdempotent)$ ./internal/api
```

Первая команда относится к старому production; две последующие — к исправленному. Здесь приведён argv: селектор с `|` передаётся одним аргументом.

`go.mod` требует Go 1.26.2. Переиспользован ранее идентифицированный `go1.27.4 windows/amd64`; текущий preflight подтвердил тот же executable SHA-256 `0176dbac02ff27ef54c6bc5b316c7c2a2a89f7c8cf5fd314a0e03d6d2b924113`. Использованы существующие изолированная Source и caches. Конфигурации закрепляют прежний module cache, `GOENV=off`, `GOWORK=off`, `MCPHUB_E2E_SCHEDULER=none`, пустые native liveness и GUI spawn flags. Тот же неизменённый native wrapper направляет временные файлы в собственную область запуска на разрешённом D и очищает унаследованные `MCPHUB_*`. Новая постоянная среда не создавалась.

## 5. Приёмка исходных ресурсов

**Таблица 4. Пять исходных кампаний; их статусы сохранены раздельно.**

| Кампания | Команды / потоки | Исходный результат | Контроллер, с |
| --- | ---: | --- | ---: |
| Preflight | 5 / 10 | PASS/CLOSED | 4,7952100 |
| Test-only staging и gofmt | 5 / 10 | PASS/CLOSED | 1,1043800 |
| Distinguishing red | 2 / 4 | FAIL/CLOSED: literal JSON diagnostic oracle | 43,4098532 |
| Приёмка red, production staging и gofmt | 8 / 16 | PASS/CLOSED | 1,4246370 |
| Green default/tagged | 5 / 10 | PASS/CLOSED | 127,7982143 |
| Всего | 25 / 50 | Все исходные ресурсы приняты закрытыми | Интервалы не суммируются в test duration |

Каждый исходный process получен после завершения; Job достиг active-zero без принудительного termination; native handles закрыты. Для всех 50 потоков подтверждены worker completion, join исходного reader, EOF, закрытие pipe/capture и равенство прочитанных и сохранённых байтов. Таймаутов, ошибок join и закрытия нет. Все пять исходных controller objects получены после завершения с закрытыми captures. `stdin_mode=null`: отдельного input writer нет, поэтому `original_input_writer_joined=false` здесь не означает незавершённый writer. Независимое закрытие внешней RDC shell не заявляется.

Guard не изменён: SHA-256 `56d6ccee190472cbdacd5f0ec5f7636df3487f27ec208e0776c20c12a22b72f2`. Native command wrapper и staging helper также закреплены по исходным input pins. Новый owner, reader либо обход gate не создавались.

Original receipts восстановлены в исходном CRLF-представлении и сверены с SHA-256 из root receiving. Публичный execution-receipt — явно обозначенная семантическая JSON-проекция машинных префиксов в роли; исходные hashes/размеры сохраняются отдельно. Точные stdout восстановлены с конечным LF и совпадают с native capture SHA-256. Пустые stderr не продублированы отдельными файлами.

## 6. Проверки, Source52 и остаток

Root самостоятельно прочитал весь production preimage, diff, новый тест, recording fixture, три retention-owner и первичные Microsoft-документы, затем выполнил red/green и принял original closure. Независимый внутренний reviewer `/root/b_gate_handoff` дал static PASS без блокирующих замечаний по тем же точным postimage: проверены Calendar/Logon поля и сравнения, обе error-цепочки, rollback retention, TestMain fence, UTF-16/default semantics и все девять test-oracles, включая SnapshotPath. Reviewer native-команды не запускал. Автор пакета отдельно проверил восстановления байтов, hashes, terminal events, closure и согласованность публикационных файлов. Это внутреннее collaboration review, не внешнее ревью PR; профиль модели не приписывается.

Исторические Source52 464 адресных PASS, прежние native liveness 2 PASS и owner-control сохраняют свои исходные области. Общая матрица 464, native roundtrip и owner-control не повторялись; два смежных comparator-root адресно повторены для изменённого production. Новый production postimage ещё не входит Source52: для общего результата требуется последующая композиция, а старые результаты не переносятся на изменённый исходник.

Открыты полный matcher неизвестных XML-полей и дополнительных триггеров, публичный installed-name вызов с независимым Product, реальное действие/child readiness, setup/install/upgrade/cancel/recovery и итоговый состав #660 + #669. Контракт runtime Run по поколению регистрации здесь не изменён. [Карта владельцев](../remaining-scheduler-owners.md) обновлена только для этого EndBoundary-контракта; прежние пакеты не переписаны. Общий маршрут A–D остаётся в [плане #664](https://github.com/applicate2628/mcp-local-hub/blob/fix/p0-test-entry-preserve-20261121/.plans/2026-11/open-pr-integration-20261117.md).

## 7. Свидетельства и источники

**Таблица 5. Файлы пакета.**

| Файл | Назначение |
| --- | --- |
| [execution-receipt.json](execution-receipt.json) | Пять исходных config/receipts/root receiving, оригинальные hashes, closure и явная проекция путей |
| [trace-summary.json](trace-summary.json) | Точные root/subtest/package события, интервалы и capture hashes |
| [red-default.jsonl](red-default.jsonl) | Исходный failing stdout прежнего production, без изменения escaped JSON |
| [api-default.jsonl](api-default.jsonl), [api-tagged.jsonl](api-tagged.jsonl) | Точные stdout исправленного source |
| [source-applicability.json](source-applicability.json) | Base, pre/postimage, наблюдавшиеся hashes, source status и границы |
| [artifact-bindings.json](artifact-bindings.json) | SHA-256 и размеры staged файлов; сам manifest исключён из самоссылки |

1. Microsoft, [EndBoundary (triggerBaseType) Element](https://learn.microsoft.com/en-us/windows/win32/taskschd/taskschedulerschema-endboundary-triggerbasetype-element): деактивация и применимость к Calendar/Logon.
2. Microsoft, [triggerBaseType Complex Type](https://learn.microsoft.com/en-us/windows/win32/taskschd/taskschedulerschema-triggerbasetype-complextype): общий optional EndBoundary.
3. Exact base [liveness_task.go](https://github.com/applicate2628/mcp-local-hub/blob/162b3ac43762cbee7438a74708a505153a6de286/internal/api/liveness_task.go) и [канонический writer](https://github.com/applicate2628/mcp-local-hub/blob/162b3ac43762cbee7438a74708a505153a6de286/internal/scheduler/scheduler_liveness_xml.go).
4. Предыдущие отдельные области: [native liveness](../liveness-native-20261129/README.md), [owner-control](../owner-control-20261129/README.md).

Публикация должна пройти неизменённый native gate в существующей ветке #660 с обратным чтением точного commit. Этот пакет сам по себе не утверждает завершённую публикацию, общий PASS нового head либо внешнее одобрение.
