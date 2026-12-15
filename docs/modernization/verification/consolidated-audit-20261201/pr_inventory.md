# Аудит портфеля открытых PR MCPHub — 1 декабря 2026

> **Датированный снимок, сохранённый в `271347ed`.** Факты и исходные ограничения ниже сохранены; формулировки «следующий шаг» относятся к тому срезу. Оперативная очередь заменена [текущим разделом единого плана](../../../../.plans/2026-11/open-pr-integration-20261117.md) и [повторным аудитом](../plan-reaudit-20261201/README.md). Ремонт ссылок #623, публикация #660 R2 и Runtime13 metadata binding уже учтены там как выполненные в своих пределах. Этот отчёт не назначает их повторно.


## Область и итог

Проверены метаданные **всех 43 открытых PR**, полный перечень их изменённых путей, точные head/base SHA, формальные отзывы и состояние веток обсуждений. Два последовательных GitHub-снимка дали одинаковые 43 пары head/base. Все PR — Draft, все созданы `applicate2628`, назначенных исполнителей и запрошенных ревьюеров в метаданных нет.

**Это аудит портфеля и принимающих границ, не заключение о корректности всех 5 808 перечисленных изменений и не полная приёмка продукта.** Дополнительно прочитаны отдельные производственные дельты новых PR и актуальные фрагменты текущего рабочего плана. Никакие тесты, CI, установки, платные модели, изменения GitHub или веток не запускались.

Главные результаты:

1. Опубликованный [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) уже содержит весь runtime/test-полезный остаток [#669](https://github.com/applicate2628/mcp-local-hub/pull/669), [#674](https://github.com/applicate2628/mcp-local-hub/pull/674), [#677](https://github.com/applicate2628/mcp-local-hub/pull/677) и Serena-проекцию [#672](https://github.com/applicate2628/mcp-local-hub/pull/672). Повторная реализация не нужна; отдельные PR сохраняют тематическое владение, отзывы и доказательства.
2. [#660](https://github.com/applicate2628/mcp-local-hub/pull/660) и [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) сильно перекрываются: 96 общих путей вне документации, 78 одинаковых postimage blob и 18 разных. Владельца Scheduler нельзя заменить копированием целого файла из установщика, и наоборот.
3. У текущих 43 head нет ни одного формального отзыва, привязанного к этому head. Всего получено 33 отзыва, все COMMENTED на прежних SHA; APPROVED — 0. Неразрешённых inline threads — 0. Отсутствие замечаний и отсутствие ревью различаются.
4. В живом плане [#623](https://github.com/applicate2628/mcp-local-hub/pull/623) сохранились указатели на закрытый и заменённый [#658](https://github.com/applicate2628/mcp-local-hub/pull/658). Канонический порядок уже принадлежит [#664](https://github.com/applicate2628/mcp-local-hub/pull/664); нужен минимальный ремонт указателей, не ещё один план.
5. Старые base SHA у [#665](https://github.com/applicate2628/mcp-local-hub/pull/665)/[#666](https://github.com/applicate2628/mcp-local-hub/pull/666)/[#667](https://github.com/applicate2628/mcp-local-hub/pull/667) сами по себе не требуют нового runtime-прогона: между указанным ими `f78059f...` и текущим родителем `072e1259...` изменились только документы/артефакты доказательств.
6. Подготовленные локально исправления не объявлены отсутствующими: текущий план уже хранит urgent [#660](https://github.com/applicate2628/mcp-local-hub/pull/660)/[#682](https://github.com/applicate2628/mcp-local-hub/pull/682), provider work, [#624](https://github.com/applicate2628/mcp-local-hub/pull/624) receive и другие исходные квитанции. В таблицах ниже «ещё не опубликовано» не означает «ещё не реализовано».

## Оглавление

- [1. Первичные источники и полнота](#1-первичные-источники-и-полнота)
- [2. Подтверждённые замечания](#2-подтверждённые-замечания)
- [3. Карта владельцев](#3-карта-владельцев)
- [4. Явные зависимости](#4-явные-зависимости)
- [5. Новые PR: реализация и остаток](#5-новые-pr-реализация-и-остаток)
- [6. Оптимальный порядок без повторной работы](#6-оптимальный-порядок-без-повторной-работы)
- [7. Точный реестр 43 PR](#7-точный-реестр-43-pr)
- [8. Границы проверки](#8-границы-проверки)
- [Термины и сокращения](#термины-и-сокращения)

## 1. Первичные источники и полнота

**Таблица 1. Источники.**

| № | Источник | Что он доказывает |
|---|---|---|
| S1 | [Открытые PR, API](https://api.github.com/repos/applicate2628/mcp-local-hub/pulls?state=open&per_page=100) | 43 номера, названия, Draft, head/base, author/assignees/reviewer requests; повторный снимок без движения |
| S2 | `/pulls/{n}/files?per_page=100&page=k` для каждого номера | Полные изменённые пути для 42 PR; все страницы до последней |
| S3 | [#664 detail](https://api.github.com/repos/applicate2628/mcp-local-hub/pulls/664), [merge-base compare](https://api.github.com/repos/applicate2628/mcp-local-hub/compare/ffd49b26724ccdb372ad458107be6b8802c2adb3...072e1259c7a9ab580ec549f968040c8454dcc0be?per_page=1), полные Git trees обоих SHA | Для #664 API заявляет 3 791 путь и 66 commits; /files отдаёт максимум 3 000. Независимое сравнение неполных tree-узлов не использовалось: оба recursive tree имеют truncated=false, итог ровно 3 791 |
| S4 | `/pulls/{n}/reviews?per_page=100`, GraphQL reviews и review_threads для всех 43 | Тип/автор/точный commit каждого отзыва, resolved state обеих существующих веток #635 |
| S5 | [Полное дерево #671](https://api.github.com/repos/applicate2628/mcp-local-hub/git/trees/d4b20539420e2e5f6abb839819a4a797482a257a?recursive=1) | 3 820 tree entries, truncated=false; сравнение postimage blob всех PR с фактическим принимающим деревом |
| S6 | [Старый родитель f780 → текущий 072](https://api.github.com/repos/applicate2628/mcp-local-hub/compare/f78059f582ea0bef8f2b1cd2adc89c18ff0cac82...072e1259c7a9ab580ec549f968040c8454dcc0be?per_page=1) и оба полных tree | Шесть новых commits, 2 154 изменённых пути, ноль за пределами docs/.plans/work-items |
| S7 | [Текущий Rust-план #623](https://github.com/applicate2628/mcp-local-hub/blob/ab0207e23911683cbbb7e422229ffaad52040d4c/docs/modernization/plans/rust-independent-execution-plan-2026-11-12.md#L5), [закрытый #658](https://github.com/applicate2628/mcp-local-hub/pull/658) | Устаревшая маршрутизация на заменённый план |
| S8 | Переданные Root актуальные фрагменты рабочего plan/status (до 01 Dec 16:45 UTC) | Существование подготовленных локальных кандидатов и текущих hold; полная перепроверка их исполнения в этот аудит не входила |
| S9 | [Текущее Shared Governance](https://github.com/applicate2628/Orchestrarium/blob/main/shared/AGENTS.shared.md), [CLAUDE.md master](https://github.com/applicate2628/mcp-local-hub/blob/b74b15b7d85516cc75779b09484c0f7f24908f15/CLAUDE.md) | Повторное использование владельцев/доказательств, функциональная приёмка до расширения, точные review gates, manual-only CI |

Root AGENTS.md отсутствует в tracked master: Contents API вернул 404, полный Git tree файла не содержит. Root отдельно передал действующие существенные локальные правила из сгенерированного AGENTS: повторное использование существующей среды/сервисов, не останавливать занятые серверы, исходная идентичность процесса, простой единственный владелец, минимальные неповторяющиеся проверки. Эта разница не использована как причина остановить read-only аудит.

Полный перечень путей со статусами и blob SHA сохранён в соседнем staging-файле `pr_inventory_compact.json`. Он предназначен для проверки Root, не является новым каноническим планом и не требует самостоятельной публикации. Все 5 808 строк учитывают повторяющиеся пути в разных PR; это не число уникальных файлов репозитория.

## 2. Подтверждённые замечания

### F1. Повторная реализация нескольких уже принятых исходных дельт не нужна

**Условие:** продолжение [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) или массовое обновление его композиции.

**Доказательство:** сравнение конкретных file blob SHA из PR с полным tree `d4b20539...` [S2, S5]:

| Владелец | Уже совпадает в #671 | Что ещё остаётся отдельно |
|---|---|---|
| [#674](https://github.com/applicate2628/mcp-local-hub/pull/674) | `internal/cbuild/exec.go` = `7383127d122f56cbdadf1770d6dc045b83109fd6`; `exec_test.go` = `92ba5e5ce1eed466c0d1912b3eae4c3fdffd0edf` | Review и применимая квалификация; не новый перенос алгоритма |
| [#677](https://github.com/applicate2628/mcp-local-hub/pull/677) | `internal/lldb/bridge.go` = `78d7d8ac020f73426bdb26f29105108f9a4f8a37`; `bridge_startup_test.go` = `ca340a73dc76ad001306e7386a0bf8d0b8ae606a` | Реальный LLDB/installed маршрут; текущий план уже готовит обычный Windows запуск |
| [#669](https://github.com/applicate2628/mcp-local-hub/pull/669) | `secrets_init_recovery.go` = `fdbf9f162d8f0b2ec1fe0847282ed68cb2ff22b9`; `secrets_init_recovery_lock_test.go` = `e3e8c209c168aafdfe03d644d4bd15d669555a46` | Тематическая provenance и нужные общие gates |
| [#672](https://github.com/applicate2628/mcp-local-hub/pull/672) | Оба generator-файла, manifest и release.yaml совпадают по blob; отдельно прочитаны и семантически сравнены обе строки Serena в v1/v2 — совпадают целиком | Весь JSON-каталог отличается из-за других provider rows; его нельзя заменять файлом из #672 |
| [#668](https://github.com/applicate2628/mcp-local-hub/pull/668) | 6 из 8 исходных/тестовых файлов уже совпадают | `managed_backend_install.go` и `state_read_beneath_root_windows.go` расходятся; требуется чтение конкретного остатка, не повтор всего PR |

**Следствие:** повторный перенос или реализация создадут лишнее взаимодействие с уже полученными изменениями. **Действие:** сохранить тематического владельца и ссылки на его проверки; в принимающий набор включать только доказанный остаток. Это не основание закрывать PR: требуемое ревью/приёмка остаются открытыми.

### F2. Два места действующего Rust-плана направляют работу в закрытый предшественник

В [#623](https://github.com/applicate2628/mcp-local-hub/pull/623) на `ab0207e...` файл [`rust-independent-execution-plan-2026-11-12.md:5`](https://github.com/applicate2628/mcp-local-hub/blob/ab0207e23911683cbbb7e422229ffaad52040d4c/docs/modernization/plans/rust-independent-execution-plan-2026-11-12.md#L5) называет [#658](https://github.com/applicate2628/mcp-local-hub/pull/658) «единственным планом»; [строка 15](https://github.com/applicate2628/mcp-local-hub/blob/ab0207e23911683cbbb7e422229ffaad52040d4c/docs/modernization/plans/rust-independent-execution-plan-2026-11-12.md#L15) повторяет текущий порядок через него. [#658](https://github.com/applicate2628/mcp-local-hub/pull/658) закрыт без merge 21 ноября 2026 и прямо сообщает `Replaced by #664` с сохранением исходников [S7].

**Условие/последствие:** исполнитель читает актуальный head #623 как инструкцию к продолжению и попадает на устаревшую ветку планирования.

**Минимальное исправление в существующем владельце #623:** заменить эти два живых указателя на канонический план [#664](https://github.com/applicate2628/mcp-local-hub/pull/664); датированные сведения R25 сохранить как историю. Отдельный новый план/PR не нужен. Текущая header-таблица на старые 27 PR и master 0.4.65 тоже датирована 21 ноября; её нельзя принимать за снимок сегодняшних 43 PR.

### F3. Большое пересечение #660/#671 требует приёма дельт у владельца

**Таблица 3. Крупные пересечения исходников.** Здесь «вне документов» исключает `docs/.plans/.reports/work-items` и распространённые артефакты данных; равенство относится к целому конечному blob, не к совпадению названия функции.

| PR | Общих путей | Одинаковые конечные blob | Разные конечные blob |
|---|---:|---:|---:|
| [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) / [#666](https://github.com/applicate2628/mcp-local-hub/pull/666) | 15 | 0 | 15 |
| [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) / [#665](https://github.com/applicate2628/mcp-local-hub/pull/665) | 3 | 0 | 3 |
| [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) / [#664](https://github.com/applicate2628/mcp-local-hub/pull/664) | 4 | 1 | 3 |
| [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) / [#660](https://github.com/applicate2628/mcp-local-hub/pull/660) | 96 | 78 | 18 |
| [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) / [#659](https://github.com/applicate2628/mcp-local-hub/pull/659) | 41 | 26 | 15 |
| [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) / [#653](https://github.com/applicate2628/mcp-local-hub/pull/653) | 3 | 1 | 2 |
| [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) / [#637](https://github.com/applicate2628/mcp-local-hub/pull/637) | 3 | 0 | 3 |
| [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) / [#628](https://github.com/applicate2628/mcp-local-hub/pull/628) | 3 | 0 | 3 |
| [#668](https://github.com/applicate2628/mcp-local-hub/pull/668) / [#627](https://github.com/applicate2628/mcp-local-hub/pull/627) | 3 | 0 | 3 |
| [#666](https://github.com/applicate2628/mcp-local-hub/pull/666) / [#665](https://github.com/applicate2628/mcp-local-hub/pull/665) | 4 | 0 | 4 |
| [#666](https://github.com/applicate2628/mcp-local-hub/pull/666) / [#664](https://github.com/applicate2628/mcp-local-hub/pull/664) | 4 | 0 | 4 |
| [#666](https://github.com/applicate2628/mcp-local-hub/pull/666) / [#660](https://github.com/applicate2628/mcp-local-hub/pull/660) | 9 | 0 | 9 |
| [#666](https://github.com/applicate2628/mcp-local-hub/pull/666) / [#659](https://github.com/applicate2628/mcp-local-hub/pull/659) | 3 | 0 | 3 |
| [#666](https://github.com/applicate2628/mcp-local-hub/pull/666) / [#637](https://github.com/applicate2628/mcp-local-hub/pull/637) | 4 | 0 | 4 |
| [#660](https://github.com/applicate2628/mcp-local-hub/pull/660) / [#659](https://github.com/applicate2628/mcp-local-hub/pull/659) | 9 | 0 | 9 |
| [#644](https://github.com/applicate2628/mcp-local-hub/pull/644) / [#625](https://github.com/applicate2628/mcp-local-hub/pull/625) | 6 | 0 | 6 |
| [#643](https://github.com/applicate2628/mcp-local-hub/pull/643) / [#637](https://github.com/applicate2628/mcp-local-hub/pull/637) | 4 | 0 | 4 |

Главная граница — [#660](https://github.com/applicate2628/mcp-local-hub/pull/660) Scheduler ↔ [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) installer. Общие файлы включают `internal/api/install.go`, `liveness_task.go`, `weekly_refresh.go`, `internal/cli/setup.go`. Текущий локальный план уже связывает urgent однохунковую коррекцию liveness с #660 и отдельно forward setup relay с #671; это правильное владение, его не требуется переоткрывать.

**Риск:** применение целого расходящегося файла из одного PR в другой потеряет соседнюю причину/проверку или неявно сменит контракт. **Действие:** приём через имеющуюся карту preimage/postimage и композицию по owner slices. Сам факт общего файла не доказывает дублирование поведения.

[#627](https://github.com/applicate2628/mcp-local-hub/pull/627) и [#668](https://github.com/applicate2628/mcp-local-hub/pull/668) также делят три Go-reader файла, все три конечных blob различны. Это передано как обязательная граница сверки владельцев; глубокий Rust/FFI аудит выполняется отдельной веткой Root, здесь не повторён.

### F4. Текущий review status нельзя назвать PASS

33 формальных review submissions принадлежат прежним SHA и все имеют `COMMENTED`; нет `APPROVED`. 21 PR не имеют формальных reviews вообще: #682, #681, #680, #679, #678, #677, #676, #675, #674, #673, #672, #671, #669, #668, #667, #666, #665, #664, #663, #661, #637.

У [#635](https://github.com/applicate2628/mcp-local-hub/pull/635) были два bot threads — оба разрешены. Они относятся к прежнему источнику и не создают PASS текущего head. На остальных 42 PR threads не получены. GraphQL возвращает `is_resolved`, а не `isResolved`; в итоговом подсчёте использовано фактическое поле [S4].

Отсутствие GitHub-assignee не означает отсутствия технического владельца: владельцы приведены в таблице 4. Не запускать платный review или manual CI ради заполнения метаданных без действующего разрешения. В пределах этого аудита ни одного приглашения/комментария боту не отправлено.

### F5. Разница base SHA детей #664 не является исходной регрессией

API объектов [#665](https://github.com/applicate2628/mcp-local-hub/pull/665), [#666](https://github.com/applicate2628/mcp-local-hub/pull/666), [#667](https://github.com/applicate2628/mcp-local-hub/pull/667) показывает base SHA `f78059f582ea0bef8f2b1cd2adc89c18ff0cac82`; head родителя [#664](https://github.com/applicate2628/mcp-local-hub/pull/664) — `072e1259c7a9ab580ec549f968040c8454dcc0be`.

Проверка ancestry: current ahead by 6, behind 0. Сравнение двух полных неповреждённых tree: 2 154 различия, **все** под `docs/`, `.plans/` или `work-items/`; исходные файлы не менялись [S6].

**Действие:** хранить обе точные идентичности и документировать, какая использована. Только эта разница не требует rebase, нового build, повторения принятых тестов или нового дефекта. Материальное новое изменение кода в дочернем PR по-прежнему требует собственного основания проверки.

### F6. Последняя локальная работа уже покрывает несколько видимых «пробелов»

Переданные актуальные строки plan [S8] уже содержат:

- [#682](https://github.com/applicate2628/mcp-local-hub/pull/682): опубликованный `8cfbd695` и отдельный приватный `af4c689c`, проверенные overlay leaves; чужой `isolated_stdio_windows_test.go` в worktree нужно сохранить; автоматический cleanup остаётся выключенным.
- [#660](https://github.com/applicate2628/mcp-local-hub/pull/660): exact owner one-hunk liveness patch `34a7605f...`, Windows cross-compile и адресные WSL результаты; обычная native Task Scheduler приёмка остаётся отдельно.
- [#681](https://github.com/applicate2628/mcp-local-hub/pull/681): 01 Dec 16:45 paired HFSS wheels и реальный stdio MCP на синтетических сохранённых результатах; не коммерческий solver и не установленный Hub route. Nabla-владение/hold сохраняется.
- [#680](https://github.com/applicate2628/mcp-local-hub/pull/680): Windows .124 wheel closure и отдельная .78 Project Service source-cut; это два разных результата, не взаимная замена.
- [#624](https://github.com/applicate2628/mcp-local-hub/pull/624): exact владелец encoder-aware CMake byte counting уже найден; локальный receive одного owner-варианта заменяет прежний альтернативный patch.
- OneAPI и CodeGraph diagnostic candidates существуют. По просмотренному частичному плану и публичным deltas не установлено отдельное окончательное PR-binding каждого нового пути. Это **не отсутствие реализации**; Root должен сверить текущую полную owner-строку перед переносом, не назначать вторую реализацию.

## 3. Карта владельцев

**Таблица 4. Существующие зоны ответственности.**

| Владелец PR | Ответственность | Принимающая граница / следующий осмысленный результат |
|---|---|---|
| [#664](https://github.com/applicate2628/mcp-local-hub/pull/664) | Единый интеграционный план и package/test-owner isolation | Сверить актуальную Source/Test композицию и существующие обязательные gates; не создавать новую доску |
| [#623](https://github.com/applicate2628/mcp-local-hub/pull/623) | Шесть результатов Rust-программы и решения retain-Go/миграции | Исправить текущий указатель на #664; глубокая экспериментальная проверка отдельным владельцем |
| [#628](https://github.com/applicate2628/mcp-local-hub/pull/628) | Native process observation и status | Родитель #664; сверить интеграцию с #659/#671 только в затронутых статусных файлах |
| [#665](https://github.com/applicate2628/mcp-local-hub/pull/665), [#666](https://github.com/applicate2628/mcp-local-hub/pull/666), [#667](https://github.com/applicate2628/mcp-local-hub/pull/667) | API fixtures; CLI helpers/caller state; perftools discovery/stdout | Три отдельные существующие дочерние зоны. Полный gate остаётся #664, новая тестовая платформа не требуется |
| [#663](https://github.com/applicate2628/mcp-local-hub/pull/663) | Architecture owners/policy/baseline и исправления после route extraction | Проверка той же политики и точного принимающего дерева; не объявлять baseline debt чистым |
| [#657](https://github.com/applicate2628/mcp-local-hub/pull/657), [#661](https://github.com/applicate2628/mcp-local-hub/pull/661) | Source-issued Windows test Product; semantic Serena conflict oracle | Сохранить настоящую native роль и проверку предметной ошибки; не подменять прикладной PASS компиляцией |
| [#659](https://github.com/applicate2628/mcp-local-hub/pull/659) | Неизвестное наблюдение порта/PID в stop/install | Причина/статус наблюдения до мутации; интеграционный потребитель #671 |
| [#660](https://github.com/applicate2628/mcp-local-hub/pull/660) | Task Scheduler, generation/snapshot/rollback и persistent target | Принимать urgent liveness здесь; обычная native qualification подготовленного delta остаётся. A01 original111480 и strict8 original112140 уже independently accepted scoped по latest v34; сохранять этот результат, actual plain setup/full installed scope отдельно pending |
| [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) | Windows installation/update/recovery и нужная композиция | Получить ровно owner deltas, затем обычный installed Product acceptance; не переносить обратно всё в #660 |
| [#669](https://github.com/applicate2628/mcp-local-hub/pull/669), [#668](https://github.com/applicate2628/mcp-local-hub/pull/668) | Release failure secrets-lock; одноразовое consumption/close reader | #669 код уже в #671; #668 два расходящихся файла требуют узкого reconciliation |
| [#632](https://github.com/applicate2628/mcp-local-hub/pull/632) → [#635](https://github.com/applicate2628/mcp-local-hub/pull/635) → [#643](https://github.com/applicate2628/mcp-local-hub/pull/643) → [#649](https://github.com/applicate2628/mcp-local-hub/pull/649) → [#637](https://github.com/applicate2628/mcp-local-hub/pull/637) | UV discovery → native qualification publisher → оригинальные lifetime owners → qualification home → реальная Serena preparation/integration | Сохранять chain; missing native preparation fixture принадлежит #637. Исторический PASS другого Product не переносится |
| [#646](https://github.com/applicate2628/mcp-local-hub/pull/646), [#647](https://github.com/applicate2628/mcp-local-hub/pull/647), [#650](https://github.com/applicate2628/mcp-local-hub/pull/650), [#653](https://github.com/applicate2628/mcp-local-hub/pull/653), [#654](https://github.com/applicate2628/mcp-local-hub/pull/654), [#655](https://github.com/applicate2628/mcp-local-hub/pull/655) | Python preference; Windows Git env; relay qualification protocol; TCP budget/header/zone; Ready readback; finalization/registry lifetime | Адресные Serena fixes под общей приёмкой chain; у разных файлов/контрактов отдельные владельцы |
| [#672](https://github.com/applicate2628/mcp-local-hub/pull/672) | Serena release descriptor/manifest/generated catalog rows | Семантика уже в #671; перепроецировать ровно строку при изменении других provider rows |
| [#625](https://github.com/applicate2628/mcp-local-hub/pull/625) → [#644](https://github.com/applicate2628/mcp-local-hub/pull/644) → [#631](https://github.com/applicate2628/mcp-local-hub/pull/631), отдельно [#627](https://github.com/applicate2628/mcp-local-hub/pull/627) | Rust process-owner → identity → Go/Rust FFI; anchored reader | Экспериментальная квалификация; production wiring не выводится из имени PR или библиотечного PASS |
| [#629](https://github.com/applicate2628/mcp-local-hub/pull/629), [#626](https://github.com/applicate2628/mcp-local-hub/pull/626) | Производственный Relay; измерительный/SDK consumer | #629 владеет поведением, #626 измеряет его; не смешивать benchmark с разрешением на новый runtime |
| [#624](https://github.com/applicate2628/mcp-local-hub/pull/624) | CMake trace bounded projection/error/cancellation | Единственный encoder-count вариант из действующего owner; затем адресная принимающая проверка |
| [#673](https://github.com/applicate2628/mcp-local-hub/pull/673), [#677](https://github.com/applicate2628/mcp-local-hub/pull/677) | GDB session; LLDB bridge early exit | Отдельные native contracts. LLDB исходники уже в #671; actual debugger/installed route остаётся своей проверкой |
| [#674](https://github.com/applicate2628/mcp-local-hub/pull/674), [#675](https://github.com/applicate2628/mcp-local-hub/pull/675), [#676](https://github.com/applicate2628/mcp-local-hub/pull/676) | CBuild tail buffer; diagnostic report prefix; Hub recent events | Сохранять отдельные задержку/память/I/O обещания; buffer уже в #671 |
| [#678](https://github.com/applicate2628/mcp-local-hub/pull/678), [#679](https://github.com/applicate2628/mcp-local-hub/pull/679) | Общий CMake delimiter; общий ICO writer | Чистые reuse-срезы с двумя действительными потребителями; дополнительные обёртки не нужны |
| [#680](https://github.com/applicate2628/mcp-local-hub/pull/680) | Graphify Project Service launcher/authority | Stack поверх #671; .78 source-cut не расширять по одной лишь .124 catalog-строке |
| [#681](https://github.com/applicate2628/mcp-local-hub/pull/681) | HFSS exporter validation before artifact write | Получить принятый immutable provider source через исходного владельца; installed route отдельно |
| [#682](https://github.com/applicate2628/mcp-local-hub/pull/682) | Unattended cleanup preview-only | Принимать проверенный bounded correction без завершения всего Rust/installer портфеля |

## 4. Явные зависимости

**Таблица 5. GitHub base edges.**

| PR | Родитель / база | Base SHA в PR | Состояние связи |
|---|---|---|---|
| [#680](https://github.com/applicate2628/mcp-local-hub/pull/680) | [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) | `d4b20539420e2e5f6abb839819a4a797482a257a` | Точное совпадение с опубликованным родителем в снимке |
| [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) | `codex/release-0.4.66-source` (база выпуска; вне открытой очереди) | `8d31c8abdd88468ee1b5b1a6ac102c8f25327611` | Точное совпадение с опубликованным родителем в снимке |
| [#667](https://github.com/applicate2628/mcp-local-hub/pull/667) | [#664](https://github.com/applicate2628/mcp-local-hub/pull/664) | `f78059f582ea0bef8f2b1cd2adc89c18ff0cac82` | API показывает прежний f780; у родителя 072. Разница только в документации. |
| [#666](https://github.com/applicate2628/mcp-local-hub/pull/666) | [#664](https://github.com/applicate2628/mcp-local-hub/pull/664) | `f78059f582ea0bef8f2b1cd2adc89c18ff0cac82` | API показывает прежний f780; у родителя 072. Разница только в документации. |
| [#665](https://github.com/applicate2628/mcp-local-hub/pull/665) | [#664](https://github.com/applicate2628/mcp-local-hub/pull/664) | `f78059f582ea0bef8f2b1cd2adc89c18ff0cac82` | API показывает прежний f780; у родителя 072. Разница только в документации. |
| [#664](https://github.com/applicate2628/mcp-local-hub/pull/664) | [#628](https://github.com/applicate2628/mcp-local-hub/pull/628) | `ffd49b26724ccdb372ad458107be6b8802c2adb3` | Точное совпадение с опубликованным родителем в снимке |
| [#649](https://github.com/applicate2628/mcp-local-hub/pull/649) | [#643](https://github.com/applicate2628/mcp-local-hub/pull/643) | `85a0f021a1e267b35645af5019c2591cabb1e86e` | Точное совпадение с опубликованным родителем в снимке |
| [#644](https://github.com/applicate2628/mcp-local-hub/pull/644) | [#625](https://github.com/applicate2628/mcp-local-hub/pull/625) | `a2dd0ee8ced2ab06a7940ad544cd48d8aa231e39` | Точное совпадение с опубликованным родителем в снимке |
| [#643](https://github.com/applicate2628/mcp-local-hub/pull/643) | [#635](https://github.com/applicate2628/mcp-local-hub/pull/635) | `81d84cc80096ddba216b482e9fb9601a1728bfc6` | Точное совпадение с опубликованным родителем в снимке |
| [#637](https://github.com/applicate2628/mcp-local-hub/pull/637) | [#649](https://github.com/applicate2628/mcp-local-hub/pull/649) | `a4274b4e6902c508a0a99a86b9c7c7bd1bad8d7c` | Точное совпадение с опубликованным родителем в снимке |
| [#635](https://github.com/applicate2628/mcp-local-hub/pull/635) | [#632](https://github.com/applicate2628/mcp-local-hub/pull/632) | `fd2d8969392a402c9826288d3d614de9f8d4ff31` | Точное совпадение с опубликованным родителем в снимке |
| [#631](https://github.com/applicate2628/mcp-local-hub/pull/631) | [#644](https://github.com/applicate2628/mcp-local-hub/pull/644) | `f211482c735ffd1b37a733f57f809aff6fe6fce2` | Точное совпадение с опубликованным родителем в снимке |

Остальные PR целятся в `master` `b74b15b7d85516cc75779b09484c0f7f24908f15`. GitHub base edges не исчерпывают поведенческие зависимости. Например, #671 получает Scheduler/port deltas из #660/#659 по принятой композиции, хотя формально имеет базу выпуска `codex/release-0.4.66-source`.

## 5. Новые PR: реализация и остаток

**Таблица 6. #672–#682.** Результаты тестов в этой таблице сообщены в PR/актуальном plan; данный аудит не переисполнял их.

| PR | Реализовано / прочитано | Известный предел и остаток |
|---|---|---|
| [#682](https://github.com/applicate2628/mcp-local-hub/pull/682) | [`gui_cleanup_ticker.go:123`](https://github.com/applicate2628/mcp-local-hub/blob/8cfbd695481e0c15b15cf434f64be8466c222bc2/internal/cli/gui_cleanup_ticker.go#L123) отправляет `apply:false`; строка 185 добавляет `preview_only:true`; исходный opt-out остаётся | Public patch не равен установленному исправлению; локальный кандидат уже есть. Сохранить OFF до принятого deployment, не придумывать orphan identity по PID/count |
| [#681](https://github.com/applicate2628/mcp-local-hub/pull/681) | HFSS adapter включает `require_validation_pass`; extractor сначала формирует comparator result в памяти и отказывает до замены outputs | Последний local wheel/MCP A–B уже есть; actual installed Hub/provider pin и Nabla ownership отдельно |
| [#680](https://github.com/applicate2628/mcp-local-hub/pull/680) | Полностью прочитан новый Graphify launcher resource reader; [строки 14, 23](https://github.com/applicate2628/mcp-local-hub/blob/0aeb20de3dca9b216a7bfa7299ee14c5bf8dc233/internal/api/graphify_original_launcher.go#L14) допускают точный hash и 39 936 bytes, затем передают данные существующим original/prepared checks | Это сознательный .78 source-cut. .124 wheels не автоматически допустимы. Нужен реальный two-project route/read/retire/rollback у существующего owner |
| [#679](https://github.com/applicate2628/mcp-local-hub/pull/679) | Общий [`branding.PackPNGICO`](https://github.com/applicate2628/mcp-local-hub/blob/e1d06433aa0d52a4031c95b98faa41bb7aaea776/internal/branding/ico.go#L13) заменяет два реальных writer-потребителя; tray single image offset22 сохранён | PR сообщает byte/pixel и двухплатформенные проверки. Источник не включён в #671/master; installed GUI не квалифицирован |
| [#678](https://github.com/applicate2628/mcp-local-hub/pull/678) | [Общие delimiter helpers](https://github.com/applicate2628/mcp-local-hub/blob/d996d8c7b68497f79dded3173427d4bb42a3e979/internal/vcpkgmcp/internal/cmakelex/delimiter.go#L5) для двух reader-потребителей; собственная семантика tokens/evaluation остаётся в consumers | Не дублирует #624 CMake trace projection. PR сообщает exhaustive equivalence и две платформы; speed claim отсутствует |
| [#677](https://github.com/applicate2628/mcp-local-hub/pull/677) | Один `cmd.Wait` публикует child result; readiness и termination читают тот же closed channel; полный production diff прочитан | Реальный LLDB session не доказан fixture timing. Source уже в #671; текущий план готовит matching runtime libraries |
| [#676](https://github.com/applicate2628/mcp-local-hub/pull/676) | Полный production diff прочитан: выбираются последние n физических строк до JSON split | Файл всё ещё читается целиком. Это снижение parsing allocations, не I/O или end-to-end latency claim |
| [#675](https://github.com/applicate2628/mcp-local-hub/pull/675) | Полный production diff прочитан: стандартные readers удерживают prefix+1, хвост читается до EOF ради late read error | Это bounded allocation, не сокращение I/O и не installed VTune/Dr. Memory acceptance |
| [#674](https://github.com/applicate2628/mcp-local-hub/pull/674) | Полный production diff прочитан: bounded byte ring сохраняет tail, truncation и независимые snapshots | Exact source/test уже в #671. Измерения replay не равны CMake compilation speed или peak RSS |
| [#673](https://github.com/applicate2628/mcp-local-hub/pull/673) | Перечень 11 файлов, размер/границы production deltas и PR evidence прочитаны; полный session.go/source review не выполнялся | PR сообщает native GDB+SDK run; исходный installed-route latency остаётся отдельной приёмкой. Не объявлять full review по метаданным |
| [#672](https://github.com/applicate2628/mcp-local-hub/pull/672) | Просмотрена release/catalog generator дельта; прочитаны полные обе Serena rows; все шесть полезных projections уже присутствуют в #671 | Это dev pin 2.1.1.dev0; не повод для нового bump/downgrade. Whole catalog replacement потеряет provider updates |

Применение Ponytail здесь ограничено доказанным reuse: #678 и #679 заменяют реальные повторения; #674 использует подходящую byte-ring структуру, существующий `container/ring` имеет другую модель данных. Оснований добавлять ещё один слой, новую библиотеку или искусственно дробить эти небольшие срезы по прочитанному материалу не найдено. Это не формальная оценка всех оставшихся файлов.

## 6. Оптимальный порядок без повторной работы

1. **Продолжить существующий admission и сохранение состояния.** Root сверяет полный текущий plan/status с последними source/host/receiving квитанциями. Публичный snapshot не отменяет локальные подготовленные исправления. Не повторять уже принятые одинаковые проверки.
2. **Принимать причинные срочные исправления у своих владельцев.** #682 сохраняет автоматический cleanup выключенным до фактического исправления; #660 получает доказанный persistent liveness target; #671 получает только его требуемую installer projection и уже отдельно проверенный forward relay slice. Не ждать всего Rust-port для независимой полезной исправленной функции.
3. **Разрешать только нужные source/fixture gates.** Для #665/#666/#667/#664 — существующие receiving и qualification owners. Старый parent SHA детей здесь документальный, source retest только от него не требуется. Для native Serena — имеющийся #637 publisher/fixture; не заменять настоящий preparation caller-only stub.
4. **Получить один определённый принимающий набор для следующей Product-приёмки.** Изменённые после прежних receipts исходники принимаются явно. Уже включённые #669/#672/#674/#677 не переносятся снова. #668/#660/#659 принимаются по остаткам, без перезаписи соседнего owner.
5. **Выполнить узкую функциональную приёмку следующего admitted сценария в существующем обычном Windows окружении.** Только затем требуемый общий gate для полученной композиции. Latest v34 принимает A01 original111480 и strict8 original112140 scoped (57 commands / 114 captures; public exits 0,0,0,0,1,0,0,1). Historical A01 FAIL/timeout сохраняются как история; actual plain setup и full installed A остаются pending. Найденный private Source20/Producer19 1553fef5f448eb6ed3df92395f9f040339e985ca отличается от b444 continuation; exact receiving уточняет pipeline audit. Предыдущие результаты не переписываются. Этот пункт — маршрут, тесты в данном аудите не запускались.
6. **Независимые provider/native lanes продолжать параллельно только при действительном разнесении.** #680 project routing, #681 HFSS owner, #673 GDB, #677 LLDB, #678/#679 reuse; не создавать постоянную среду, второй монитор или новую очередь. .124 catalog delivery и .78 Project Service contract остаются раздельными входами.
7. **После принятой рабочей функции выполнить необходимые проверки/ревью exact delta.** Отсутствующее формальное review не называем PASS; затраты/CI не инициируем вне действующего разрешения. Результат публикуется только в соответствующие существующие PR и единый план #664 по установленному Root порядку.
8. **Устранить две живые ссылки #623→#658 при следующем обновлении документа владельца.** Сохранить исторические receipts, не размножать полные narrative copies. Ничего из 43 PR не закрывать автоматически по равенству отдельных файлов.

## 7. Точный реестр 43 PR

**Таблица 7. Зафиксированные публикационные границы.** `head` — проверенная вершина ветки PR; `base` — поле GitHub PR на момент снимка. Все строки — Draft. «Прежние SHA» означает, что ни один полученный формальный review не имеет commit_id, равный текущему head; это не оценка всех существующих внешних артефактов ревью.

| PR и название | Изменённых путей | Head SHA | Base SHA | Base ref | Формальные reviews |
|---|---:|---|---|---|---|
| [#682](https://github.com/applicate2628/mcp-local-hub/pull/682) — Make unattended orphan cleanup preview-only | 2 | `8cfbd695481e0c15b15cf434f64be8466c222bc2` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | Нет |
| [#681](https://github.com/applicate2628/mcp-local-hub/pull/681) — Reject invalid HFSS mesh exports before replacing artifacts | 3 | `72c1b6c8905b1ef085349b4671edcdd988aae939` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | Нет |
| [#680](https://github.com/applicate2628/mcp-local-hub/pull/680) — Support the pinned Windows Graphify launcher in Project Service | 6 | `0aeb20de3dca9b216a7bfa7299ee14c5bf8dc233` | `d4b20539420e2e5f6abb839819a4a797482a257a` | `codex/windows-installer-review` | Нет |
| [#679](https://github.com/applicate2628/mcp-local-hub/pull/679) — Share the PNG-in-ICO writer for branding and tray icons | 5 | `e1d06433aa0d52a4031c95b98faa41bb7aaea776` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | Нет |
| [#678](https://github.com/applicate2628/mcp-local-hub/pull/678) — Share CMake delimiter scanning between vcpkg readers | 4 | `d996d8c7b68497f79dded3173427d4bb42a3e979` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | Нет |
| [#677](https://github.com/applicate2628/mcp-local-hub/pull/677) — Report when LLDB exits before opening its port | 2 | `f0792db6fc406ff0d2aa2a07736e258b69a19006` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | Нет |
| [#676](https://github.com/applicate2628/mcp-local-hub/pull/676) — Parse only the requested Hub log tail | 2 | `6557d9f5ec9f9a29f34a6536179137589b303348` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | Нет |
| [#675](https://github.com/applicate2628/mcp-local-hub/pull/675) — Bound memory for diagnostic report previews | 6 | `9fe44b94881671c8bb72dcd8b67dc16d1a73539d` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | Нет |
| [#674](https://github.com/applicate2628/mcp-local-hub/pull/674) — perf(cbuild): retain saturated command output in a bounded ring | 2 | `3fdb7c6df417b49c82ef49185afda5f799d86e6a` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | Нет |
| [#673](https://github.com/applicate2628/mcp-local-hub/pull/673) — fix(gdb): bound startup, command I/O and native shutdown | 11 | `56978213d22ec05430a4329efe0d9cc50b85ffea` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | Нет |
| [#672](https://github.com/applicate2628/mcp-local-hub/pull/672) — fix(serena): pin 2.1.1.dev0 in the bundled catalog | 6 | `2a8bb770329468d8d209205524ebf1e76fdc72f1` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | Нет |
| [#671](https://github.com/applicate2628/mcp-local-hub/pull/671) — Windows installer updates and clean recovery | 377 | `d4b20539420e2e5f6abb839819a4a797482a257a` | `8d31c8abdd88468ee1b5b1a6ac102c8f25327611` | `codex/release-0.4.66-source` | Нет |
| [#669](https://github.com/applicate2628/mcp-local-hub/pull/669) — fix(api): retain secrets recovery lock release failures | 5 | `9566953d00ba509686caff50ff050bad405731ce` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | Нет |
| [#668](https://github.com/applicate2628/mcp-local-hub/pull/668) — fix(api): retain reader close failures and consume handles once | 13 | `6e1652156130f77c4cda2b17dfa92209881064fd` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | Нет |
| [#667](https://github.com/applicate2628/mcp-local-hub/pull/667) — fix(perftools): bound discovery probes and isolate stdout fixture | 13 | `312c3e7a0237a589cbafb896732fd6be4130d4d2` | `f78059f582ea0bef8f2b1cd2adc89c18ff0cac82` | `fix/p0-test-entry-preserve-20261121` | Нет |
| [#666](https://github.com/applicate2628/mcp-local-hub/pull/666) — test(cli): bind helper admission and caller state before package setup | 76 | `15bd59a7cd2f0a5a4495215eb8f5dcf3c20a54d4` | `f78059f582ea0bef8f2b1cd2adc89c18ff0cac82` | `fix/p0-test-entry-preserve-20261121` | Нет |
| [#665](https://github.com/applicate2628/mcp-local-hub/pull/665) — test(api): validate helper roles before creating package fixtures | 33 | `a68238635c26522a0ae0aa65e2489d9ceac05a8a` | `f78059f582ea0bef8f2b1cd2adc89c18ff0cac82` | `fix/p0-test-entry-preserve-20261121` | Нет |
| [#664](https://github.com/applicate2628/mcp-local-hub/pull/664) — test: preserve package isolation and qualify GUI helper ownership | 3791 | `072e1259c7a9ab580ec549f968040c8454dcc0be` | `ffd49b26724ccdb372ad458107be6b8802c2adb3` | `perf/rx16-native-observation-20261112` | Нет |
| [#663](https://github.com/applicate2628/mcp-local-hub/pull/663) — fix(archguard): preserve baseline ownership after route extraction | 56 | `028ea1b37c6bf13c4a798320aa7476721017e211` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | Нет |
| [#661](https://github.com/applicate2628/mcp-local-hub/pull/661) — test(cli): require semantic Serena conflict validation failures | 1 | `7e9c11501b9f28ad25fe9104f2259313377a02bf` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | Нет |
| [#660](https://github.com/applicate2628/mcp-local-hub/pull/660) — fix(scheduler): preserve task query results and hidden lookups | 317 | `f542c85fe32412210b235ee98207000abdef297a` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 1 COMMENTED, прежние SHA |
| [#659](https://github.com/applicate2628/mcp-local-hub/pull/659) — fix(api): preserve unknown port observations in stop decisions | 50 | `8fc01c8d0752c5fd01fce3078bdfcc289a0e1292` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 1 COMMENTED, прежние SHA |
| [#657](https://github.com/applicate2628/mcp-local-hub/pull/657) — test(windows): issue a native canonical command Product fixture for RunV5 | 8 | `4db9eed47ec7c2c6af806dc158eae4b60d9a207b` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 1 COMMENTED, прежние SHA |
| [#655](https://github.com/applicate2628/mcp-local-hub/pull/655) — fix(serena): settle preparation before canceling work context | 15 | `b66fa1273ad190344b5dec39e4d9dcf43785e293` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 1 COMMENTED, прежние SHA |
| [#654](https://github.com/applicate2628/mcp-local-hub/pull/654) — fix(serena): receive Ready readback with its original byte bound | 2 | `fae2b3d5f3b7f2034397c313d201ac08504d53c8` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 1 COMMENTED, прежние SHA |
| [#653](https://github.com/applicate2628/mcp-local-hub/pull/653) — fix(serena): validate TCP query budgets, Windows headers and IPv6 zones | 4 | `d6f7500e3fc0a39bf0776f658cd0742c7a41f58f` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 1 COMMENTED, прежние SHA |
| [#650](https://github.com/applicate2628/mcp-local-hub/pull/650) — fix(serena): preserve qualification bindings and request budgets | 4 | `15bd6d6ec25761b6bd8601ef80e7f7396829b624` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 1 COMMENTED, прежние SHA |
| [#649](https://github.com/applicate2628/mcp-local-hub/pull/649) — fix(serena): bind qualification home to the owned directory | 2 | `a4274b4e6902c508a0a99a86b9c7c7bd1bad8d7c` | `85a0f021a1e267b35645af5019c2591cabb1e86e` | `fix/serena-cleanup-parent-observation-20261114` | 1 COMMENTED, прежние SHA |
| [#647](https://github.com/applicate2628/mcp-local-hub/pull/647) — fix(serena): own Windows Git subprocess environment | 3 | `61c02022035d9076626d1cfbdae2d9d211f0dc75` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 1 COMMENTED, прежние SHA |
| [#646](https://github.com/applicate2628/mcp-local-hub/pull/646) — fix(serena): prefer qualified system Python discovery | 2 | `737b34cfee891c40032db1b887f766f5481d65a4` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 1 COMMENTED, прежние SHA |
| [#644](https://github.com/applicate2628/mcp-local-hub/pull/644) — spike(rust): observe original process identity while retaining ownership | 29 | `f211482c735ffd1b37a733f57f809aff6fe6fce2` | `a2dd0ee8ced2ab06a7940ad544cd48d8aa231e39` | `spike/rx02-native-process-owner-20261112` | 1 COMMENTED, прежние SHA |
| [#643](https://github.com/applicate2628/mcp-local-hub/pull/643) — fix(serena): retain original owners through install and cleanup | 36 | `85a0f021a1e267b35645af5019c2591cabb1e86e` | `81d84cc80096ddba216b482e9fb9601a1728bfc6` | `fix/serena-qualification-publisher-20261114` | 1 COMMENTED, прежние SHA |
| [#637](https://github.com/applicate2628/mcp-local-hub/pull/637) — test(serena): run positive migration fixtures through real preparation | 86 | `123858ef8292aceb86d8ca7ef71d4e4dea1fec91` | `a4274b4e6902c508a0a99a86b9c7c7bd1bad8d7c` | `fix/serena-qualification-home-20261114` | Нет |
| [#635](https://github.com/applicate2628/mcp-local-hub/pull/635) — test(serena): build a source-issued native qualification publisher | 14 | `81d84cc80096ddba216b482e9fb9601a1728bfc6` | `fd2d8969392a402c9826288d3d614de9f8d4ff31` | `fix/serena-qualified-uv-path-20261114` | 3 COMMENTED, прежние SHA |
| [#632](https://github.com/applicate2628/mcp-local-hub/pull/632) — fix(serena): discover UV from the qualified execution PATH | 2 | `fd2d8969392a402c9826288d3d614de9f8d4ff31` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 1 COMMENTED, прежние SHA |
| [#631](https://github.com/applicate2628/mcp-local-hub/pull/631) — spike(ffi): qualify versioned original-process identity across Go and Rust | 189 | `cfd43402251b5840a0271ac7b67fb2cc037b8972` | `f211482c735ffd1b37a733f57f809aff6fe6fce2` | `spike/rx02-native-identity-20261114` | 2 COMMENTED, прежние SHA |
| [#629](https://github.com/applicate2628/mcp-local-hub/pull/629) — fix(relay): bound responses and preserve negotiated session ownership | 40 | `21e42037976be8d9f35a85df222631ff2effbd65` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 1 COMMENTED, прежние SHA |
| [#628](https://github.com/applicate2628/mcp-local-hub/pull/628) — fix(status): observe Windows process identity and RSS through one handle | 34 | `ffd49b26724ccdb372ad458107be6b8802c2adb3` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 3 COMMENTED, прежние SHA |
| [#627](https://github.com/applicate2628/mcp-local-hub/pull/627) — spike(rust): anchored verified file reader with native replacement and cap tests | 58 | `f8a40d56c22f2b864e19583b926a000e557d2c46` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 2 COMMENTED, прежние SHA |
| [#626](https://github.com/applicate2628/mcp-local-hub/pull/626) — test(perf): relay workload and executable-size control before Rust migration | 20 | `e1c989b8d2eb59db6e600536179902064db97df8` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 1 COMMENTED, прежние SHA |
| [#625](https://github.com/applicate2628/mcp-local-hub/pull/625) — spike(rust): qualify process-owner lifecycle, launch context and native failures | 14 | `a2dd0ee8ced2ab06a7940ad544cd48d8aa231e39` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 1 COMMENTED, прежние SHA |
| [#624](https://github.com/applicate2628/mcp-local-hub/pull/624) — perf(cmaketrace): retain bounded records and qualify terminal cancellation | 35 | `ff6542daba2d139024fe4dc0fb86a6a1be14255b` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 1 COMMENTED, прежние SHA |
| [#623](https://github.com/applicate2628/mcp-local-hub/pull/623) — docs: cross-platform Rust roadmap, COM boundaries and targeted Python reduction | 430 | `ab0207e23911683cbbb7e422229ffaad52040d4c` | `b74b15b7d85516cc75779b09484c0f7f24908f15` | master | 6 COMMENTED, прежние SHA |

## 8. Границы проверки

Фактически выполнено:

- Полная, пагинированная/компенсированная tree comparison инвентаризация каждого из 43 PR; 5 808 file-delta строк; все нужные resolved states.
- Сопоставление blob всего принимающего #671 с каждым source payload, семантическое сравнение Serena rows v1/v2, проверка полного doc-only advancement #664.
- Чтение выбранных новых production deltas и Graphify parser, текущих шести этапов Rust-плана и указателей, последних доступных фрагментов рабочего plan.
- Повторный readback списка PR без изменения количества/head/base.

Не выполнено и не заявляется:

- Полное line-by-line code/security review каждого PR; подробное #625/#627/#631 и #664–#667 review принадлежит параллельным специалистам.
- Исполнение тестов, build/vet/race, native product/installer/GUI/solver/provider приёмка, performance profiling.
- Полный аудит CI/check-runs и просмотр всех issue-comment timeline/reactions. Отсутствие нынешнего formal review доказано, отсутствие всех возможных внешних review receipts не утверждается.
- Верификация локальных частных patches/receipts beyond переданного актуального plan, live host state или процесса. Это работа Root и владельцев исполнения.
- Merge, close, rewrite, remote write, bot trigger, installation, публикация, процессное вмешательство или новая среда.

**Результат:** пригодная для Root карта существующей очереди, доказанные совпадения и две точные устаревшие ссылки. Полный портфель не объявлен готовым.

## Термины и сокращения

- **PR (pull request)** — запрос включения изменений в репозиторий.
- **SHA / blob** — точный Git-идентификатор commit или содержимого файла; равный blob означает одинаковые Git-байты файла.
- **Head / base / merge base** — вершина PR, назначенная база и общий исходный предок сравнения.
- **Postimage / preimage** — конечные/исходные байты принимаемой дельты.
- **Draft** — открытый черновик; сам по себе не разрешение merge.
- **COMMENTED / APPROVED** — формальные состояния GitHub review; COMMENTED не означает одобрение.
- **Fixture** — контролируемые тестовые входы и окружение; их успех не равен установленному продукту.
- **Source-cut** — точно ограниченный принятый набор исходных/поставляемых байтов.
- **FFI (foreign function interface)** — граница вызовов между Go и Rust.
- **MCP (Model Context Protocol)** — протокол взаимодействия клиента с инструментальным сервером.
- **EOF (end of file)** — подтверждённое завершение потока.
- **Native / installed acceptance** — проверка на реальной целевой ОС / установленного продукта с его действительными владельцами и жизненным циклом.
