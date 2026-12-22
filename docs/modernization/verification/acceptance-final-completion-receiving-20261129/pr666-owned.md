<!-- recovered-cli-current-20261128:start -->
## Source12 и приёмка — 29 ноября 2026

**[Source `ac5fc23b…` опубликован](https://github.com/applicate2628/mcp-local-hub/commit/ac5fc23b75963c1b5a28294cbda5bdb90db8d893) с четырьмя тестовыми исправлениями. Stage63: 8 выбранных корневых тестов API PASS/CLOSED в default и те же 8 — с тегом `test_state_path_env`. PASS обеих полных команд ещё не получен.**

Tree `150e7f079b0133d9436f8bc03f4256b3be1ef195`; единственный parent `a81628ec65cd2d1946ff00dd6cd2b44725166a70`. Точный Source принят: **4891 файл / 225267918 B**; контрольные суммы, Git-карты, полный индекс и публичное дерево согласованы. Четыре изменённых тестовых файла: 84983 B, +159 B относительно parent; 4887 файлов неизменны. Commit25 и push19 PASS/CLOSED.

### Исправления и проверка

Два теста планирования установки — `TestDefaultInstallScopeUnchanged` и глобальная установка без daemon — используют существующую функцию `preparePreflightBinaryChecks(t)` для подготовки продуктовых образов; API test executable больше не подставляется вместо продукта. Общая конфигурация W10 получила нейтральное имя. Её исходный timeout Codex уже равен ожидаемым 45 секундам: настоящий перенос stdio→HTTP сохраняет прежние настройки. Согласованы имена файла/записи и ожидаемый Server в synthetic receiving.

Реальная запись файла, основная логика managed registration, журнал, проекция состояния, события, проверяемые условия, счётчики вызовов и Go timeout сохранены. Production-код не менялся. Произвольное несовпадение прежнего timeout и manifest этим исправлением не проверено и не устранено.

Таблица 1. Область результатов.

| Запуск | Фактическая область |
|---|---|
| Stage61 | FAIL/CLOSED на подготовке модулей; тесты не запускались. |
| Stage62 | **FAIL/CLOSED**. Default: 7 PASS/1 FAIL; tagged NOT_RUN. Synthetic conflict сохранён с исходным результатом. |
| Stage63 | **8+8 выбранных корневых тестов API PASS/CLOSED**; адресный прогон не заменяет полный API/CLI и 44 обязательных наблюдения. |
| Прежний r11 | Full FAIL/UNKNOWN; tagged NOT_RUN. Отдельная приёмка данных API и подтверждение физического завершения не превращают его в full PASS. |
| Изолированные ACK-проверки | 9 PASS; runtime без изменений, причина фактического отказа r11 не доказана. |

По API r11 сумма округлённых длительностей 2005 завершённых корневых тестов — 298,82 с; семь failed roots дали 0,08 с. Незавершённые PriorStartedHistory и /ready имеют длительность UNKNOWN; panic 0s не является измерением. Вложенные длительности не складываются с родительскими. Стек FlushFileBuffers при общем timeout 5m не доказывает отдельное зависание или единственную причину в дисковом вводе-выводе.

### Остаток полной приёмки

```bash
go build ./... && go vet ./... && go test -count=1 -timeout 5m ./...
go test -tags=test_state_path_env -count=1 -timeout 5m ./internal/api/ ./internal/cli/
```

На Source12 обе команды пока NOT_RUN. Нужны 14 миграционных + 2 канонических + 3 API stderr + 3 CLI stderr в каждом режиме — **44 наблюдения**, затем отдельный отказ с неверным SHA на том же сохранённом образе API из namespace. Восстановленный отказ NOT_RUN до full PASS/CLOSED; исторический argv остаётся UNIDENTIFIED.

Исторические 717 CLI-сценариев = 712 PASS + 5 SKIP, 720 наблюдений / 4 запуска / 3 Source сохранены отдельно. Full-v6 FAIL/CLOSED и старый отдельный full-v8 UNKNOWN не переоценены. Прежний producer7 PASS/CLOSED не квалифицирует новые продуктовые образы автоматически.

Новое размещение runtime в двух ограниченных временных каталогах на существующем томе R ожидает решения пользователя и не применено. Границы и контрольные суммы предложения приведены в пакете по ссылке ниже. Исходники, продуктовые образы и долговременные результаты остаются в согласованной D-области; установленные инструменты остаются на прежних местах. Нужны точная передача кеша, полный прогон, собственное ревью, доказательства в PR и уборка закрытых ненужных копий. PR остаётся Draft; merge не выполнялся.

[Единый отчёт](https://github.com/applicate2628/mcp-local-hub/blob/fix/p0-test-entry-preserve-20261121/.plans/2026-11/open-pr-integration-20261117.md) · [Пакет продолжения](https://github.com/applicate2628/mcp-local-hub/blob/fix/p0-test-entry-preserve-20261121/docs/modernization/verification/acceptance-final-completion-20261129/README.md) · [Карта оригиналов](https://github.com/applicate2628/mcp-local-hub/blob/fix/p0-test-entry-preserve-20261121/docs/modernization/verification/acceptance-final-completion-20261129/source-bindings.json)
<!-- recovered-cli-current-20261128:end -->
