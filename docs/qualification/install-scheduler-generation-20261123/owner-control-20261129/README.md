# Приёмка сохранённого OFF и результата допуска автоматического запуска

**29 ноября 2026 года: два существующих API-корня прошли в каждом режиме; новый CLI-корень с двумя ветвями также прошёл в каждом режиме. FAIL и SKIP отсутствуют.** Приняты закрытыми 25 исходных команд и 50 исходных потоков вывода пяти кампаний. Один предварительный probe сохранил собственный FAIL/CLOSED; тестовые кампании — PASS/CLOSED. Производственный код и зависимости не менялись.

## Содержание

- [1. Источник и граница](#1-источник-и-граница)
- [2. Проверенные контракты](#2-проверенные-контракты)
- [3. Результаты и воспроизведение](#3-результаты-и-воспроизведение)
- [4. Приёмка исходных ресурсов](#4-приёмка-исходных-ресурсов)
- [5. Исправление области Source52](#5-исправление-области-source52)
- [6. Проверка и остаток](#6-проверка-и-остаток)
- [7. Свидетельства](#7-свидетельства)

## 1. Источник и граница

Основа — #660 commit `49d2d8add91d3d57339b1f4dbe713c2e34f2c293`, tree `01ccab7ab995897b6b06cde13d6252dda61bd847`. API проверялся на чистой основе. Для CLI добавлен только `internal/cli/supervise_ensure_alive_admission_test.go`, 4922 B, SHA-256 `3a46f415c7d8e347db14d41d6b48b049d7ac4ce0d99aad699e1794f5c3517f91`, Git blob `d23e50b2fdefcd65236f60346b6bc4ef77d7573c`. Native gofmt не предложил изменений.

Полные Git blob/size pins и наблюдавшиеся SHA-256 содержатся в [source-applicability](source-applicability.json) и [execution-receipt](execution-receipt.json). Конечный tracked diff пуст; единственный untracked source — новый тест. Его байты не менялись при исполнении. Публикация добавляет документацию к той же проверенной основе; полный новый head не объявляется квалифицированным.

## 2. Проверенные контракты

**Таблица 1. Предмет приёмки и границы.**

| Проверка | Что подтверждено | Граница |
| --- | --- | --- |
| API `TestGUIAutomaticAdmissionRetainsPostAdmissionReleaseFailure` | Callback исполнен один раз; после контролируемого отказа функции release сохранены `GUIAutomaticStartError.Admitted=true`, `ErrLockReleaseUnconfirmed` и исходная причина. Собственный flock освобождён cleanup. | Настоящий временный settings file/flock с подменённой функцией release; это не системный сбой Windows unlock. |
| API `TestGUIOwnerControlPreservesLegacyOffAndUnrelatedSettings` | Legacy read не создаёт settings; Stop, повтор Stop, отказ stale Resume и корректный Resume сохраняют явный autorun OFF и чужой ключ. Недопустимый control не вызывает operation. | Файловый API-контракт, без установленного Product. |
| CLI `verified-supervise-owner-task` | Один task callback, ноль standalone; типизированный admitted outcome и причина сохранены в stdout и единственном ожидаемом durable event. | Callback возвращает уже сформированный синтетический исход; готовность ребёнка остаётся unverified. |
| CLI `standalone-under-live-gui` | Один standalone callback, ноль task; те же гарантии представления исхода и причины. | GUI probe подменён; реальный процесс и задача не запускаются. |

CLI сохраняет best-effort return nil. В stdout нет обычного FAILED, обещания retry или утверждения успешного relaunch; durable event сохраняет всю многострочную ошибку и явное `readiness unverified`. Оба launcher callbacks заменены, marker recovery выключен до фонового worker, marker reset подменён. Все seams восстанавливаются через `t.Cleanup`; подтесты последовательны и используют отдельные временные каталоги.

## 3. Результаты и воспроизведение

**Таблица 2. Тестовые события; время пакета отдельно от native command.**

| Срез / режим | Roots PASS | Subtests PASS | Package elapsed | Native command elapsed |
| --- | ---: | ---: | ---: | ---: |
| API default | 2 | 0 | 0,418 с | 89,9658567 с |
| API tagged | 2 | 0 | 5,403 с | 52,3834396 с |
| CLI default | 1 | 2 | 0,267 с | 152,1637506 с |
| CLI tagged | 1 | 2 | 5,357 с | 71,6507785 с |

Package PASS не добавляется к числу корней. Native command включает сборку пакета; эти интервалы не являются сравнительным benchmark. Новые наблюдения не прибавляются к историческому счётчику 464 Source52.

```text
go test -json -count=1 -p=1 -parallel=1 -timeout 5m -run ^(TestGUIAutomaticAdmissionRetainsPostAdmissionReleaseFailure|TestGUIOwnerControlPreservesLegacyOffAndUnrelatedSettings)$ ./internal/api
go test -tags=test_state_path_env -json -count=1 -p=1 -parallel=1 -timeout 5m -run ^(TestGUIAutomaticAdmissionRetainsPostAdmissionReleaseFailure|TestGUIOwnerControlPreservesLegacyOffAndUnrelatedSettings)$ ./internal/api
go test -json -count=1 -p=1 -parallel=1 -timeout 5m -run ^TestEnsureAliveAutomaticAdmissionUnconfirmedKeepsLaunchOutcome$ ./internal/cli
go test -tags=test_state_path_env -json -count=1 -p=1 -parallel=1 -timeout 5m -run ^TestEnsureAliveAutomaticAdmissionUnconfirmedKeepsLaunchOutcome$ ./internal/cli
```

Здесь показан argv, а не готовая shell-строка: селектор с `|` нужно передавать одним аргументом. Go `go1.27.4 windows/amd64`; executable SHA-256 `0176dbac02ff27ef54c6bc5b316c7c2a2a89f7c8cf5fd314a0e03d6d2b924113`. Использованы прежняя изолированная рабочая копия и собственные module/build caches. `GOPROXY=off`, `GOSUMDB=off`, `GOTOOLCHAIN=local`, `GOFLAGS=-mod=readonly`, `CGO_ENABLED=0`, `GOENV=off`, `GOWORK=off`. Scheduler backend — `MCPHUB_E2E_SCHEDULER=none`; native QA и GUI spawn flags пусты. Wrapper удаляет унаследованные `MCPHUB_*`. Все временные пути находятся в разрешённой рабочей области на D; новых постоянных сред нет.

## 4. Приёмка исходных ресурсов

**Таблица 3. Раздельные результаты исходных кампаний.**

| Кампания | Команды / потоки | Результат | Контроллер, с |
| --- | ---: | --- | ---: |
| Первичный preflight | 5 / 10 | FAIL/CLOSED: ordinary-path probe выявил существующий link родителя guard | 2,1655467 |
| Адресная диагностика путей | 3 / 6 | PASS/CLOSED: точный guard и tool pins сохранены | 2,1742960 |
| API | 6 / 12 | PASS/CLOSED | 144,8735329 |
| Staging и gofmt CLI | 5 / 10 | PASS/CLOSED | 1,0328345 |
| CLI | 6 / 12 | PASS/CLOSED | 224,7951609 |

Первый отказ произошёл до тестов. Диагностика установила существующий link только у read-only guard input; writable source, temp и caches проверены отдельно как обычные пути. Guard не изменён: SHA-256 `56d6ccee190472cbdacd5f0ec5f7636df3487f27ec208e0776c20c12a22b72f2`. Новый reader/controller и обход существующего owner не создавались.

Каждый исходный process собран, Job достиг active-zero без принудительного termination, native handles закрыты. Для всех 50 output streams подтверждены worker completion, join исходного reader, EOF, pipe close, capture close и совпадение прочитанных/сохранённых байтов. Таймаутов и ошибок закрытия нет. Все пять исходных controller objects получены после завершения с закрытыми captures; первая кампания имеет exit 1, остальные exit 0. Отдельное независимое закрытие внешней RDC shell этим не заявляется.

Original receipts сохранены по SHA-256; публичный execution-receipt — явно обозначенная JSON-проекция машинных префиксов в роли. Восстановление исходного CRLF-представления совпало с хэшами original controller receiving. Точные четыре stdout JSONL совпали с capture SHA-256. Пустые stderr закреплены квитанциями без отдельных дублирующих файлов.

## 5. Исправление области Source52

При сравнении отдельных #660 commits можно ошибочно принять появление файла в этой ветке за отсутствие кода в композиции. Полная e66-опись показывает, что Source52 уже наследовал:

**Таблица 4. Прежние и текущие одинаковые Git blob.**

| Файл | Git blob |
| --- | --- |
| `internal/cli/supervise_ensure_alive.go` | `51ca5cb71b95fa6d2bcbeef9d9a6f99f9106938f` |
| `internal/cli/supervise_ensure_alive_test.go` | `8e761545323a4a25c6397265e076b85b516f3181` |
| `internal/api/settings_test.go` | `5500235f5bbcacbe935d0afa58cf9b9fe0810278` |

Девять замен e66→Source6d и единственная замена Source6d→Source52 этих путей не касаются. [Полная e66-опись](https://github.com/applicate2628/mcp-local-hub/blob/83f56f95f4b94d02a54e609eb4ad47441722c2ae/docs/modernization/verification/composed-functional-source-20261126/text-source-reconstruction-363b/e66-tree-files.tsv), [девять замен](https://github.com/applicate2628/mcp-local-hub/blob/83f56f95f4b94d02a54e609eb4ad47441722c2ae/docs/modernization/verification/composed-functional-source-20261126/source6d-363b/source.json) и [Source52](https://github.com/applicate2628/mcp-local-hub/blob/83f56f95f4b94d02a54e609eb4ad47441722c2ae/docs/modernization/verification/composed-functional-source-20261126/source52-363b/README.md) закрепляют эту цепочку.

Прежнее сообщение `fb12f3e9` о четырёх stopped и двух allowed cases сохраняет свою область; точные исходные mode/selector/closure здесь не установлены. Эта матрица не повторялась. Для двух API-root не заявляется абсолютное историческое NOT_RUN. Новый CLI-тест дополняет конкретный consumer-контракт синтетического admitted outcome. Описание [предыдущей native liveness-приёмки](../liveness-native-20261129/README.md) и [карта владельцев](../remaining-scheduler-owners.md) исправлены без изменения прежних тестовых результатов.

## 6. Проверка и остаток

Основной исполнитель прочитал API producer, CLI ветви и TestMain/fixtures, проверил native input pins, форматирование, точные terminal events, неизменность source и original closure. Независимый внутренний reviewer отдельно сверил две callback-ветви, JSON event assertions, restoration всех seams и отсутствие worker/process launch. Материальных статических дефектов не найдено. Это не внешнее ревью итоговых PR-коммитов.

Установленный lifecycle, реальный action/child readiness, runtime Run по поколению регистрации и весь итоговый состав #660 + #669 не получили общего PASS. Legacy cleanup, остановка по порту, dry-run, setup/watchdog, StrictMode/autostart/recovery, WeeklyRefreshSet и явные удаления сохраняют точные прежние области и остаток. Native liveness 2 PASS и Source52 464/POSIX не повторялись. Общий маршрут — [план #664](https://github.com/applicate2628/mcp-local-hub/blob/fix/p0-test-entry-preserve-20261121/.plans/2026-11/open-pr-integration-20261117.md).

## 7. Свидетельства

**Таблица 5. Публикуемый пакет.**

| Файл | Назначение |
| --- | --- |
| [execution-receipt.json](execution-receipt.json) | Пять исходных кампаний, configs, input pins, closure и прозрачная проекция путей |
| [trace-summary.json](trace-summary.json) | Root/subtest/package счётчики, размеры и SHA-256 stdout |
| [api-default.jsonl](api-default.jsonl), [api-tagged.jsonl](api-tagged.jsonl) | Точные API stdout |
| [cli-default.jsonl](cli-default.jsonl), [cli-tagged.jsonl](cli-tagged.jsonl) | Точные CLI stdout |
| [source-applicability.json](source-applicability.json) | Точные исходники, новый test overlay и исправление применимости Source52 |
| [artifact-bindings.json](artifact-bindings.json) | Размеры и SHA-256 всех staged файлов; собственный manifest исключён из самоссылки |

Сохранность публикации и её точный commit проверяются обратным чтением после неизменённого native gate в существующей ветке #660. Исторические FAIL/UNKNOWN/HOLD и их удерживаемые ресурсы не использованы и не переквалифицированы.
