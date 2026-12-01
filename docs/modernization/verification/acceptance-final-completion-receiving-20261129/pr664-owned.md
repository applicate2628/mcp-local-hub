<!-- recovered-acceptance-current-20261128:start -->
## Приёмка — 29 ноября 2026

**[Четыре тестовых исправления опубликованы](https://github.com/applicate2628/mcp-local-hub/commit/ac5fc23b75963c1b5a28294cbda5bdb90db8d893); 8 выбранных корневых тестов API прошли в default и те же 8 — с тегом `test_state_path_env`, PASS/CLOSED. Полная приёмка открыта.**

Точный Source `ac5fc23b…` принят: tree `150e7f07…`, parent a816, 4891 файл / 225267918 B; SHA/Git-карты, полный индекс и публичное дерево согласованы. Commit25/push19 — PASS/CLOSED. Stage61 — подготовка FAIL/CLOSED, без тестов; stage62 — FAIL/CLOSED, default 7 PASS/1 FAIL, tagged NOT_RUN; stage63 — 8+8 PASS/CLOSED.

Два теста планирования установки используют существующую функцию `preparePreflightBinaryChecks(t)`; согласованы нейтральное имя W10, исходный timeout Codex 45 и Server. Реальная запись файла, основная логика, условия проверок, счётчики и бюджеты сохранены; production не менялся.

Прежний полный r11 — **FAIL/UNKNOWN**, tagged NOT_RUN. Приёмка диагностических данных API не равна full PASS. Сумма округлённых длительностей 2005 завершённых тестов — 298,82 с; длительность незавершённых root/subtest UNKNOWN. Стек FlushFileBuffers не доказывает отдельное зависание. Девять изолированных ACK-проверок PASS; runtime не менялся, причина r11 не доказана.

```bash
go build ./... && go vet ./... && go test -count=1 -timeout 5m ./...
go test -tags=test_state_path_env -count=1 -timeout 5m ./internal/api/ ./internal/cli/
```

На Source12 обе команды NOT_RUN; **44 обязательных наблюдения не квалифицированы**: 14 миграционных + 2 канонических + 3 API stderr + 3 CLI stderr на режим. Восстановленный отказ с неверным SHA NOT_RUN до full PASS/CLOSED; исторический argv UNIDENTIFIED.

История: 717 = 712 PASS + 5 SKIP, 720 наблюдений / 4 запуска / 3 Source. Full-v6 FAIL/CLOSED и отдельный старый full-v8 UNKNOWN сохранены. Producer7 PASS/CLOSED относится к прежней композиции.

Новое размещение runtime в двух ограниченных временных каталогах на существующем томе R ожидает решения пользователя и не применено. Границы и контрольные суммы предложения — в пакете ниже. Исходники, продукт и результаты остаются в согласованной D-области; установленные инструменты остаются на прежних местах. Уникальное сохраняется до публикации; trash — после закрытия владельцев и отсутствия потребителей. Draft, без merge.

[Единый отчёт](https://github.com/applicate2628/mcp-local-hub/blob/fix/p0-test-entry-preserve-20261121/.plans/2026-11/open-pr-integration-20261117.md) · [Пакет продолжения](https://github.com/applicate2628/mcp-local-hub/blob/fix/p0-test-entry-preserve-20261121/docs/modernization/verification/acceptance-final-completion-20261129/README.md)
<!-- recovered-acceptance-current-20261128:end -->
