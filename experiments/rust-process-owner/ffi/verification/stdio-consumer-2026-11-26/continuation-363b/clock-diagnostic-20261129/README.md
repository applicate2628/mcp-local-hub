# C: кандидат диагностики нулевых RPC-отсчётов

**Статус: PREPARED_NOT_RUN — локальный кандидат; не собран и не выполнен. Новый PASS не заявляется.** Подготовлены Go-overlay и точный patch относительно принятого v6 preimage. Производственный код и native DLL не менялись. Форматирование отдельного D-файла завершилось PASS/CLOSED; сборка, функциональные проверки и C-кампания остаются NOT_RUN.

## Оглавление

1. [Входы и сохранённые условия](#1-входы-и-сохранённые-условия)
2. [Что измеряет кандидат](#2-что-измеряет-кандидат)
3. [Бюджет диагностики](#3-бюджет-диагностики)
4. [План oracle](#4-план-oracle)
5. [Границы сопоставимости и оставшиеся входы](#5-границы-сопоставимости-и-оставшиеся-входы)
6. [Проверка артефактов и источники](#6-проверка-артефактов-и-источники)

## 1. Входы и сохранённые условия

**Таблица 1. Привязки кандидата.**

| Вход | Точное значение |
|---|---|
| Исторический production Source | `3ebe335a2f666a5279d7fafc31a6f4dc3feedff4` |
| Его tree | `67c13b8fc1317b4fd60e3135a3eb8a376fe01817`; 3508 files / 57144526 B |
| Exact v6 overlay | 11107 B; SHA-256 `c7218f274e9ef00906eff79975ca439f48974ef0fd9593f7198fc27a65a7b6c8` |
| Кандидат overlay | 20103 B; SHA-256 `4a3bd69e328a0c534473e2925f67ce5529db137066f1d948aab6cdefdd07a8a9` |
| Patch | 12002 B; SHA-256 `dfb29f476291606a67460e30412db8c436708adb1647e44ddb717a7c0484318c` |
| Историческая native DLL | 192512 B; SHA-256 `dfa87a10a39e9110cda735ae6a987bfa64b03446529072710723e9b6ea0dca56` |
| Её исходник | `efa73c0e23f7af16b8aa2ccb047b745a58ba4f71` |
| Общий unmarked helper | SHA-256 `46873d88b3b14a80d44abe437169ce41714389bdf30a660c4bcbc414ee2bf5e0` |
| Source go.mod | 1045 B; Git blob `b9b488ddf9ed0f2ac78e8bdcab90f77a57f2b7d3`; SHA-256 `805a7dd76431a24ebd6ce346682e7bc321e4dae0e37488448811bfa624122edd` |
| Уже существующая зависимость | `golang.org/x/sys v0.47.0`; официальный commit `9e7e939dcafac07e8ab4cffa6e5fc74908413f00` |

Связь go.mod с private Source проверена через опубликованный source-capsule manifest [2], а затем через совпадение Git blob и SHA-256 прочитанных байтов. Прямой URL private commit для этой проверки не использовался.

Исходные три сценария сохраняются в прежнем порядке: `healthy-after-canceled-observers` — 64 RPC, `final-reply` — 1 RPC, `lifetime-cancel` — 1 RPC. Внешний план должен сохранять **Go–Rust–Rust–Go**, то есть 12 случаев и 264 RPC. Go-файл сам не планирует четыре команды: это условие контроллера и будущего приёмщика.

Буквально сохранены блок `rpcStarted → RPC loop → rpcNS`, original receipt, возврат полей случая и весь блок отмены/остановки/закрытия. Сохраняются original identity, 6 закрытых файлов, 8 completion signals, тот же original owner, terminal receipt и stop deadline; для native evidence остаётся прежний predicate `original_job_exited || (members_exited && accounting_known)`. Существующие 2 s stop, 5 s natural drain и 10 s observer bounds не меняются. Внешние work/test/cleanup budgets должны остаться 190/180/10 s [1].

## 2. Что измеряет кандидат

QPC — Windows `QueryPerformanceCounter`, независимый счётчик временных отметок. QPF — `QueryPerformanceFrequency`, фактическая частота этого счётчика. Две функции разрешаются до запуска helper через существующий `windows.NewLazySystemDLL`; QPF запрашивается один раз. Успех определяется возвращённым `BOOL`, поскольку `LazyProc.Call` возвращает непустой `lastErr` также при успешном вызове [3–5].

`unsafe.Pointer` адресует только локальные `int64` выходные буферы WinAPI. Преобразование находится непосредственно в `Call`. Внутренности `time.Time` не читаются.

Отдельный Go origin создаётся обычным `time.Now()` и обрамляется raw QPC-парой. Сохраняются только `time.Since(origin).Nanoseconds()`, а не сериализованная монотонная часть `time.Time`.

Для каждого RPC-случая порядок наблюдений фиксирован:

1. Go elapsed от общего origin, `go_origin_before_ns`.
2. Raw QPC `qpc_before`.
3. **Исходный** `time.Now() → существующий RPC loop → time.Since(...).Nanoseconds()`.
4. Raw QPC `qpc_after`.
5. Go elapsed от того же origin, `go_origin_after_ns`.

Внутри исходного RPC-интервала новых вызовов нет. QPC измеряет охватывающий интервал с исходными Go-чтениями часов; origin-relative Go-пара охватывает QPC-пару. После исходного receipt печатается отдельный `RUST_ADOPTION_CLOCK_DIAGNOSTIC` с arm/source/helper/mark, raw ticks, actual frequency, origin-relative значениями, исходным `rpc_ns`, ошибками и отдельными калибровками.

Для анализа используется **формула (1)**:

$$
\Delta t_{\mathrm{QPC}}=\frac{q_{\mathrm{after}}-q_{\mathrm{before}}}{f},\qquad
\Delta t_{\mathrm{QPC,ns}}=(10^9\;\mathrm{ns/s})\,\Delta t_{\mathrm{QPC}}.\tag{1}
$$

Здесь $q_{\mathrm{before}}$ и $q_{\mathrm{after}}$ — raw целочисленные отсчёты в counts; $f$ — фактические counts/s из QPF (`qpc_frequency_hz`); $\Delta t_{\mathrm{QPC}}$ — секунды, $\Delta t_{\mathrm{QPC,ns}}$ — наносекунды. Коэффициент $10^9$ переводит секунды в наносекунды. Oracle должен выполнять преобразование с точной целочисленной/рациональной арифметикой; исходные counts и frequency остаются первичными данными. При разборе JSON нужны целые без потери точности, например Python `int`: промежуточный `float64` или JavaScript `Number` может округлить 64-bit ticks. Охватывающий интервал не объявляется чистой задержкой RPC.

## 3. Бюджет диагностики

Все cost/transition probes выполняются **после трёх subtests и их cleanup**.

**Таблица 2. Конечные пределы на один процесс.**

| Проба | Число/предел | Сохраняемые данные |
|---|---:|---|
| Два последовательных QPC-чтения | 32 пары | Оба raw tick, OK/error |
| Пустой исходный Go timer: Now + Since | 32 пробы | QPC до/после и Go elapsed |
| Отдельный Since(origin) | 32 пробы | QPC до/после и origin elapsed |
| Переходы Go elapsed | До 64 проб; запрошенные 50 ms по QPC | Каждая пара QPC, Go elapsed, actual elapsed ticks, stop reason |
| Паузы переходов | Запрос 1 ms; до 63 пауз | Запрошенная длительность; фактическое время видно из QPC |

50 ms выделяют небольшой интервал наблюдения нескольких возможных переходов часов без постоянного busy wait. Это **не предположение о квантовании конкретной системы**. 1 ms паузы помогают избежать исчерпания всех проб за очень короткий burst; 64-пробный предел обеспечивает конечность, если счётчик не продвигается. Время остановки проверяется между вызовами, поэтому последняя проба, sleep или вытеснение могут превысить 50 ms. Это кооперативный предел; внешний original owner сохраняет прежние сроки.

Всего добавляется не более **328 QPC calls** и один QPF call на успешный процесс: 2 origin + 6 вокруг RPC + 192 cost + до 128 transition. Фактические ticks и причина остановки сохраняются. Ступень между наблюдёнными Go-значениями не объявляется аппаратным quantum: переходы могли быть пропущены.

## 4. План oracle

Oracle — будущий приёмщик/правило классификации; исполняемый приёмщик в этом кандидате не добавлен.

1. Принять только четыре command captures в порядке Go–Rust–Rust–Go, с прежним владельцем, отдельным terminal receiving и полным stdout/stderr без обрезки. До запуска привязать оба новых host images к этому overlay и старым входам из таблицы 1. Одного `buildinfo` commit marker недостаточно.
2. В каждом полном stdout требовать ровно один original receipt и один clock diagnostic. Arm/source/helper/mark должны совпасть между ними. Три case names, counts и целочисленные `rpc_ns` должны совпасть; `bool` не принимается как integer. Zeros сохраняются.
3. Отдельно применить прежний closure oracle. Clock failure не переписывает уже полученные original process/tree/reader facts. Отсутствующий/плохой clock receipt не считается квалификацией часов даже при exit code 0.
4. Для clock qualification требовать положительную actual frequency, успешные raw QPC reads и корректный порядок пар и всей последовательности. Проверить происхождение от одного зафиксированного machine/boot scope; несовпадение frequency между четырьмя процессами требует разбора входов. `counter_failure` и `counter_order_ambiguous_or_reversed` дают **неквалифицированную диагностику часов**. Проверка `query_failures == 0` сама по себе недостаточна.
5. Проверить limits и actual samples: 32/32/32 cost, 1–64 transition samples, requested 50000000 ns, tick budget `ceil(qpc_frequency_hz/20)`, pause 1000000 ns; stop reason должен следовать из raw данных. Overshoot фиксируется, original budgets не продлеваются. `sample_cap` без перехода — неразличающий результат.
6. Классифицировать каждый исходный `rpc_ns` по таблице 3. Read costs показывать отдельно, без вычитания и без скоростного отношения из нуля. До положительного performance claim этот диагностический прогон не используется.

**Таблица 3. Различающие результаты нового наблюдения.**

| Условия | Допустимый вывод |
|---|---|
| `rpc_ns == 0`, origin before == after, QPC inner delta > 1 tick, valid queries/order | Независимый счётчик различил охватывающий интервал, а наблюдённый Go monotonic elapsed на внешних концах не изменился |
| `rpc_ns == 0`, origin after > before | Ноль сохранён; отношение внешних проб не позволяет установить, где произошёл Go clock transition |
| QPC delta 0 или 1 tick | Для сильного различающего вывода интервал недостаточен/неоднозначен |
| Ноль не воспроизведён | Старые семь нулей не объяснены этим исходом |
| QPC error/reversal, нарушенный порядок origin values или противоречивые поля | Clock evidence неквалифицировано; raw данные сохраняются |

Порог >1 tick учитывает описанную Microsoft неоднозначность порядка до одного tick между потоками [6]. `LockOSThread` не добавляется. Все raw результаты, включая неоднозначные и нулевые, остаются в отчёте.

## 5. Границы сопоставимости и оставшиеся входы

Добавленные post-RPC QPC/origin чтения немного откладывают `cancelLifetime()`. `case_ns` включает дополнительные наблюдения, а прогрев, порядок исполнения и нагрузка могут повлиять и на прочие времена. Поэтому сохранность выражений `start_ns/rpc_ns/stop_ns/case_ns` **не означает численного равенства условий с историческим v6**. Диагностический прогон не доказывает ускорение, общий контракт Go/Rust или необходимость Rust.

Равные origin readings и положительный QPC-интервал объясняют разрешающую способность часов **только в новом наблюдении**. У исторических семи нулей независимые raw counter endpoints не сохранены; их точная историческая причина не восстанавливается задним числом.

Перед возможным выполнением остаются реальные входные проверки: доступность и exact bytes Source capsule/DLL/helper, привязка новых host binaries и controller/receiver к новому overlay, совместимость capture с дополнительной полной JSON-строкой, original owner/admission/closure. Текущее head #631 с console followup не подставляется вместо native Source efa73 или Source3ebe.

**Передача native-контекста пока неполна.** В опубликованном v6 evidence известны measure plan SHA-256 `fee8d396a39a4e9f235513f04d438ebe7336626d9ba53adbc1c69979156385cc`, original receipt SHA-256 `26595afe69d4a034cec040afadf3b4abe6bd51648681deccc262d0b4b92ae245` и campaign inputs SHA-256 `8dbb95d722b843cffa743ee3d044006af908d51454f971eef7f9f6cfcd43845d`. Native root, связанный с этим v6 выполнением, не передан. Обнаруженный старый `mcp-rust-stdio-consumer-v3` имеет собственный статус `PREPARED_NOT_EXECUTED` и не заменяет этот handoff. Поиск native-корня остановлен. Кандидат не даёт основания выполнять прогон на подставленном Source или считать старую подготовку выполненным v6.

Go остаётся основным путём; Rust — экспериментом. Reader #627, условные a217 замечания и другие продуктовые комбинации ошибок этой диагностикой не квалифицируются.

## 6. Проверка артефактов и источники

Локально повторно выполнены byte/hash проверки после форматирования: exact v6 preimage, capsule-bound go.mod, literal preservation исходного RPC-блока, closure block, original receipt и return map; сформирован exact unified diff. Внутренний независимый reviewer прочитал Go/WinAPI код. Найденный пропуск межсэмплового отката QPC исправлен и повторно прочитан. Это внутреннее чтение не заменяет внешнее ревью блока D.

**Форматирование: PASS/CLOSED; сборка, функциональные тесты и C-кампания: NOT_RUN.** Root выполнил `gofmt` только над отдельным D-файлом кандидата. Postimage проверен: 20103 B, SHA-256 `4a3bd69e328a0c534473e2925f67ce5529db137066f1d948aab6cdefdd07a8a9`. Изменились только пробелы выравнивания в 20 строках новых declarations/map; имена, типы, JSON-теги, выражения и порядок исполнения сохранены. Независимый reviewer повторно прочитал этот diff и исправленный QPC-order guard.

Original format receipt восстановлен из raw RDC text с CRLF и завершающим переводом строки: **37466 B**, SHA-256 `b7779fcee6ed3fa123dc79c1794796fb21b97b0ae12cddb0325e72acebd91894`. Проверены четыре завершённые команды, восемь original streams с EOF/close/join, reaped direct processes, active-zero Jobs и root receiving: controller exit 0, original controller reaped, captures closed, 1.4146160000236705 s.

`format-reference.json` содержит полную семантическую проекцию parsed receipt/config и root receiving. 21 абсолютный машинный путь заменён объяснённой ролью; остальные значения сохранены, обратная подстановка проверена. **Это не original receipt bytes**; их отдельный hash сохранён выше и в документе.

Рабочее дерево A с HEAD `49d2d8add91d3d57339b1f4dbe713c2e34f2c293` использовалось только как cwd и HEAD guard контроллера. Форматировался отдельный D-файл. Это дерево, его наблюдённые файлы и четыре closure receipts **не являются C Source3ebe, сборкой C или приёмкой C-кампании**. Недостающий native handoff из раздела 5 остаётся незакрытым.

`static-checks.json` фиксирует проверку postimage и применение patch в памяти к опубликованному preimage. `oracle-plan.json` содержит условия будущего приёма. `artifact-manifest.json` фиксирует окончательные pins и публикационный состав.

**Публикация: ровно семь новых файлов** — `README.md`, `clock-diagnostic.patch`, `oracle-plan.json`, `static-checks.json`, `review-notes.json`, `artifact-manifest.json`, `format-reference.json`. Exact v6 preimage уже опубликован по ссылке [1] и повторно не копируется. Полный postimage восстанавливается из него и нового patch; его размер и SHA-256 приведены в таблице 1. Локальные копии полного кандидата, base, go.mod, входного native-format postimage и raw local receipt в этот публикационный набор не входят.

**Источники**

1. [Exact consumer-v6 README и результаты](https://github.com/applicate2628/mcp-local-hub/blob/bfe37702502ac6122131997cb9c1418ab33183f4/experiments/rust-process-owner/ffi/verification/stdio-consumer-2026-11-26/continuation-363b/consumer-v6/README.md); [exact overlay](https://github.com/applicate2628/mcp-local-hub/blob/bfe37702502ac6122131997cb9c1418ab33183f4/experiments/rust-process-owner/ffi/verification/stdio-consumer-2026-11-26/continuation-363b/testdata/zz_rust_adoption_stdio_consumer_windows_test.go).
2. [Source3ebe capsule file manifest](https://github.com/applicate2628/mcp-local-hub/blob/bfe37702502ac6122131997cb9c1418ab33183f4/experiments/rust-process-owner/ffi/verification/stdio-consumer-2026-11-26/source-capsule-3ebe/source-files.json); [matching go.mod bytes](https://github.com/applicate2628/mcp-local-hub/blob/bfe37702502ac6122131997cb9c1418ab33183f4/go.mod).
3. [Official x/sys v0.47.0 DLL/Call API, immutable commit](https://github.com/golang/sys/blob/9e7e939dcafac07e8ab4cffa6e5fc74908413f00/windows/dll_windows.go).
4. [Microsoft QueryPerformanceCounter, immutable source](https://github.com/MicrosoftDocs/sdk-api/blob/656e9656bfaef34dd29cd7ee9e1146aec17e924c/sdk-api-src/content/profileapi/nf-profileapi-queryperformancecounter.md).
5. [Microsoft QueryPerformanceFrequency, immutable source](https://github.com/MicrosoftDocs/sdk-api/blob/656e9656bfaef34dd29cd7ee9e1146aec17e924c/sdk-api-src/content/profileapi/nf-profileapi-queryperformancefrequency.md).
6. [Microsoft: Acquiring high-resolution time stamps](https://github.com/MicrosoftDocs/win32/blob/docs/desktop-src/SysInfo/acquiring-high-resolution-time-stamps.md).
7. [Go1.27.4 unsafe pointer rules](https://github.com/golang/go/blob/go1.27.4/src/unsafe/unsafe.go); [Go1.27.4 Since](https://github.com/golang/go/blob/go1.27.4/src/time/time.go); [Go1.27.4 Windows nanotime](https://github.com/golang/go/blob/go1.27.4/src/runtime/sys_windows_amd64.s).
