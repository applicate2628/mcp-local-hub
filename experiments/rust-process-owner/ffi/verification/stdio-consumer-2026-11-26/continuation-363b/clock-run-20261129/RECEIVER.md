# C: приёмка четырёх исходных clock traces

**29 ноября 2026: `CLOCK_QUALIFIED` для нового полного прогона Go–Rust–Rust–Go.** Четыре исходных host-команды дали 12 случаев и 264 RPC. В восьми случаях с одним RPC исходный Go timer вернул ноль; внешние отсчёты Go от одного origin также не изменились, а независимый QPC различил охватывающие интервалы **199,6–361,3 мкс**. Это различающий результат нового наблюдения. Точная причина семи исторических нулей остаётся **UNRESOLVED** [1–3].

`CLOCK_QUALIFIED` относится к целостности и согласованности этой диагностики. Original native closure, четыре terminal PASS, технические различия Go/Rust и ограничения вывода сохранены отдельно. Приёмник не запускал native-процессы и не менял controller, guard, Source, captures или deadlines.

## Содержание

1. [Точные входы и передача данных](#1-точные-входы-и-передача-данных)
2. [Наблюдаемые интервалы](#2-наблюдаемые-интервалы)
3. [Формулы и смысл величин](#3-формулы-и-смысл-величин)
4. [Калибровки и пределы](#4-калибровки-и-пределы)
5. [Original closure и границы эквивалентности](#5-original-closure-и-границы-эквивалентности)
6. [Приёмник и воспроизведение анализа](#6-приёмник-и-воспроизведение-анализа)
7. [Проверки и источники](#7-проверки-и-источники)

## 1. Точные входы и передача данных

Production Source — `3ebe335a2f666a5279d7fafc31a6f4dc3feedff4`, tree `67c13b8fc1317b4fd60e3135a3eb8a376fe01817`. Native reconstruction, сборки и исходное закрытие ресурсов принял root. Приёмник независимо сверил переданные original receipts, их root receiving, исходные captures и observed input maps. Он не повторяет полную materialization/build qualification [1, 4].

**Таблица 1. Исполненные входы.**

| Вход | Размер, B | SHA-256 |
| --- | ---: | --- |
| Общий helper и Go host — одинаковые байты | 18820096 | `6cdf3efe3d5d469dc6dd66f27deaa5734276d75a1d75bac4857778b8b66e30ca` |
| Rust host | 18821120 | `3f1eab6d896471599b99999d728029aa4cbe0d30098d7b0f9e5855eeaed20a68` |
| Свежая DLL в обоих layouts | 192000 | `3d26489a3a8e8e809fbff984a16f84aa8e30cd943da0025f150a7d6ecff05944` |
| Исполненный overlay | 20103 | `f262cf8691925242489097814760792dca6abcbc402dfce03e4c55a6fd56f571` |
| Frozen native manifest | 6810 | `dedce99d70a96578c20ac9953559d9e91bcfe30d1334e566b7f48ff193c650ae` |

Исполненный overlay получен из опубликованного кандидата `4a3bd69e328a0c534473e2925f67ce5529db137066f1d948aab6cdefdd07a8a9` заменой единственной константы `rustAdoptionDLLSHA`. Приёмник вычислил эту замену по точным байтам и сопоставил результат с frozen pin и runtime observed maps. Исторические DLL/helper из старого oracle не подставлялись вместо свежих входов [1, 2, 4].

Четыре stdout восстановлены добавлением конечного LF и совпали с original capture SHA-256. Четыре command receipts восстановлены в единственном CRLF-представлении, совпавшем с original SHA из root receiving. Также сверены четыре exact config hashes и frozen manifest. Пустые stderr имеют стандартный SHA-256 пустой последовательности байтов [1, 3].

Для `root-receiving` передан текстовый JSON-readback с исходными controller facts и receipt SHA. Независимый hash исходных native-байтов самого root-файла не передан: локальный readback не выдаётся за такой hash. Полный журнал восстановления сохранён локально как `data-recovery-local.json`.

**Таблица 2. Самостоятельные ссылки на точные stdout.**

| Команда | Размер, B | SHA-256 |
| --- | ---: | --- |
| [01 Go](captures/01-go.stdout.txt) | 18617 | `1f1021d2f21be11850baa21a01d994aba6660e20e0d5c700d9f1e6baf55ce53c` |
| [02 Rust](captures/02-rust.stdout.txt) | 19309 | `5a04937db07be62ec73ac51473cf18456ca892b277fd2e5a31b0c4faa6db8741` |
| [03 Rust](captures/03-rust.stdout.txt) | 18533 | `954dfaecf91715ea582c196f31d9dfa3c8dd9d31b82f117694be105e8e77f244` |
| [04 Go](captures/04-go.stdout.txt) | 18617 | `e891c3bf06a5b305ed5b3158623634839d4658847b1e455b923c954d328b2b96` |

## 2. Наблюдаемые интервалы

В каждом процессе ровно один `RUST_ADOPTION_RECEIPT` и один `RUST_ADOPTION_CLOCK_DIAGNOSTIC`. Совпадают arm, Source, helper, compiled mark, порядок трёх случаев, число RPC и целочисленный `rpc_ns`. Каждый root и все три subtests имеют terminal PASS, без FAIL/SKIP. Частота QPC во всех четырёх процессах — **10 000 000 counts/s**; raw QPC и origin-relative Go последовательности не убывают [1, 3].

**Таблица 3. Четыре блока по 64 RPC: разные измерительные интервалы.**

| Команда | Исходный Go `rpc_ns`, нс | Внешний Go span, нс | Охватывающий QPC interval, нс |
| --- | ---: | ---: | ---: |
| 01 Go | 3705000 | 3705000 | 4101600 |
| 02 Rust | 3157300 | 3157300 | 3444200 |
| 03 Rust | 4206600 | 4206600 | 4261200 |
| 04 Go | 4247800 | 4247800 | 4422900 |

**Таблица 4. Восемь однократных RPC с нулевым Go timer.** Во всех строках `rpc_ns = 0` и `go_origin_after_ns - go_origin_before_ns = 0`.

| Команда | Случай | QPC delta, counts | Охватывающий QPC interval, нс |
| --- | --- | ---: | ---: |
| 01 Go | final-reply | 2869 | 286900 |
| 01 Go | lifetime-cancel | 1996 | 199600 |
| 02 Rust | final-reply | 2474 | 247400 |
| 02 Rust | lifetime-cancel | 2388 | 238800 |
| 03 Rust | final-reply | 2756 | 275600 |
| 03 Rust | lifetime-cancel | 2099 | 209900 |
| 04 Go | final-reply | 3613 | 361300 |
| 04 Go | lifetime-cancel | 2913 | 291300 |

Каждая разность из таблицы 4 превышает один tick. Согласно заранее опубликованному oracle, независимый счётчик различил охватывающий интервал, пока внешние наблюдённые Go-отметки не изменились. Этот вывод не переносится на семь старых нулей без независимых historical endpoints [2].

В [analysis.json](analysis.json) группы разделены по arm и сценарию: **шесть групп, по два block samples**, с точными min/median/max/mean и нулевыми отсчётами. 264 — число RPC, а не число независимых timing samples. Блоки из 64 RPC не смешиваются с однократными случаями. Скоростных отношений и performance claims нет.

## 3. Формулы и смысл величин

Для каждого случая исходник фиксирует порядок `Go origin before → QPC before → original Go timer/RPC loop → QPC after → Go origin after` [2]. Поэтому QPC охватывает исходную RPC-работу вместе с Go timer reads, а origin-relative Go endpoints охватывают QPC endpoints.

Пусть `q_b` и `q_a` — целочисленные QPC-отсчёты до/после в counts; `f` — фактическая положительная частота `qpc_frequency_hz` в counts/s. Тогда

\[
\Delta q = q_a-q_b,\qquad
\Delta t_{QPC,ns} = \frac{10^9\,\Delta q}{f}. \tag{1}
\]

Здесь `Δq` имеет размерность counts; деление на counts/s даёт секунды; `10^9 ns/s` переводит результат в наносекунды. При наблюдённом `f = 10^7 counts/s` формула (1) даёт ровно `100 ns` на count. Например, для первого final-reply `2869 × 100 = 286900 ns`. Это охватывающий интервал, не изолированная latency RPC.

Пусть `g_b` и `g_a` — `time.Since(origin).Nanoseconds()` на внешних концах, в нс. Их разность

\[
\Delta g = g_a-g_b \tag{2}
\]

показывает изменение этих Go-отсчётов, сохраняя нули. Исходный `rpc_ns` получен отдельными сохранёнными `time.Now()`/`time.Since()` внутри этого span. Код проверяет неотрицательность и вложенность этих Go-интервалов; абсолютные QPC ticks не объявляются UTC или boot timestamp.

Запрошенный transition budget равен `50 000 000 ns = 1/20 s`. Поэтому предел в counts равен

\[
B_q = \lceil f/20 \rceil. \tag{3}
\]

Для положительного целого `f` скрипт вычисляет `(f + 19) // 20` без float. При `10 MHz` это `500000 counts`. Источник проверяет предел между наблюдениями; последняя проба или scheduling могут превысить его, что измеряется и сохраняется, без продления original deadlines.

Все JSON-целые читаются как Python `int`, `bool` отвергается в числовых полях, float/exponent и повторные JSON keys в diagnostic receipt запрещены. Преобразования (1), средние и медианы используют `Fraction`; JSON-результат хранит числитель и знаменатель. У `rpc_block_ns_per_rpc = rpc_ns / rpc_count` единица — нс/RPC, но это только среднее внутри одного блока, не распределение отдельных запросов.

## 4. Калибровки и пределы

В каждом процессе приняты 32 QPC-pair probes, 32 пустых Go Now/Since probes и 32 Since(origin) probes. Приёмник проверяет реальный чередующийся порядок этих трёх видов внутри каждой итерации. Группировка всех QPC-pair probes перед всеми Go probes создала бы ложную последовательность [2].

**Таблица 5. Transition observations.**

| Команда | Проб | QPC elapsed, counts | QPC elapsed, нс | Overshoot, counts | QPC calls всего |
| --- | ---: | ---: | ---: | ---: | ---: |
| 01 Go | 39 | 500384 | 50038400 | 384 | 278 |
| 02 Rust | 44 | 506817 | 50681700 | 6817 | 288 |
| 03 Rust | 37 | 509441 | 50944100 | 9441 | 274 |
| 04 Go | 39 | 509264 | 50926400 | 9264 | 278 |

Все четыре stop reasons независимо выведены как `qpc_budget`; более раннего stop condition, query failure или reversal нет. В каждой последовательности есть положительные Go transitions; sample-cap-only inconclusive не возник. Число QPC calls равно `200 + 2 × transition_samples` и не превышает 328.

Все **128 пустых Go Now/Since измерений равны нулю**. Охватывающие QPC costs сохранены отдельно: для прямых QPC pairs наблюдались 0 либо 100 ns, для пустого Go timer — 0–400 ns. Значительная доля 0/1-tick QPC cost observations не даёт точной стоимости отдельного вызова. Никакой overhead не вычитается из RPC-интервалов. Запрошенная пауза 1 ms и минимальный наблюдённый Go transition не определяют аппаратный clock quantum.

Windows 11 build 26100, AMD64, UTC observation и `GetTickCount64` сохранены из frozen manifest. Они **не называются boot ID**. Приёмник не требует нового boot probe; проверяет согласованность частоты и порядка QPC в переданных четырёх исходных captures.

## 5. Original closure и границы эквивалентности

В каждой из четырёх wrapper-кампаний приняты две исходные native-команды — HEAD check и host — и четыре stream closures. Итого **8 команд, 16 потоков, четыре контроллера**, без `job_terminated`, timeout, join/close errors или truncation. В timing totals считаются только четыре host-команды. У исходных 12 consumer owners подтверждены identity, шесть закрытых файлов, восемь completion signals, прежние owner/terminal receipt/stop deadline и получение до original deadline [1, 3].

Сохранён исходный predicate `original_job_exited || (members_exited && accounting_known)`. У шести Go случаев `original_job_exited=false`, а `members_exited=true` и `accounting_known=true`. У шести Rust случаев принят `original_job_exited=true`. Эти разные свидетельства не подменяются одним флагом.

Для stop/lifetime termination исходный exit code — 1 в Go arm и 0 в Rust arm; final-reply имеет 0 в обоих. Приёмник не объявляет равенство exit conventions или полный Go/Rust API contract. Первичная cancellation отдельно остаётся только у lifetime-cancel.

Добавленные clock reads и probes меняют условия нового диагностического опыта. Никакое отношение новых времён к старым не доказывает ускорение. Исторические семь нулей остаются отдельными unresolved observations; Reader/a217, production adoption и полный продуктовый lifecycle этим пакетом не квалифицируются [2, 4].

## 6. Приёмник и воспроизведение анализа

[receive_clock.py](receive_clock.py) читает только адресованные локальные данные после `root_native_closure_accepted=true`. Он не создаёт owner, worker, timer или процесс. Исходные traces, native receipts и root receiving не переписываются. Output открывается через `xb`, поэтому существующий report не заменяется.

Для настоящей receiving-проверки нужны original native receipt bytes и локальная binding manifest `receiver-input-local.json`. Семантические публичные проекции машинных путей сохраняют смысл metadata, но не выдаются за original native bytes и не проходят под их старым SHA. Самостоятельные raw stdout из таблицы 2 сохраняют все QPC pairs и diagnostic поля.

```text
python -B receive_clock.py --input receiver-input-local.json --candidate published-candidate.go --oracle oracle-plan.json --output new-analysis.json
```

`--candidate` — точный опубликованный 20103-byte кандидат до DLL замены; `--oracle` — точные 5326 B опубликованного oracle, SHA-256 `5fd16df67039af7566ec591875a1a65097619e3b6dfda44db0356baeb6331569`. Run artifacts находятся под каталогом input manifest. Hashes, размеры, command indices, step names и original observed input keys берутся из исходного root handoff. Runtime input maps должны содержать все восемь frozen artifacts и сам frozen manifest; native config hashes должны совпасть с четырьмя frozen configs.

Статусы: `INPUT_REJECTED` — нарушена передача/привязка входов; `CLOCK_UNQUALIFIED` — clock/terminal данные не удовлетворяют oracle; `CLOCK_INCONCLUSIVE` — согласованные данные, но sample cap без Go transition; `CLOCK_QUALIFIED` — согласованная диагностика в данной области. Exit codes — соответственно 2, 2, 3 и 0. `evidence_kind=synthetic-fixture` всегда отличает локальные проверки от actual native evidence.

При повреждении или отсутствии clock receipt уже проверенный original closure сохраняется отдельно. Все raw captures остаются неизменными. Exit 0 сам по себе не служит clock qualification.

### Воспроизведение синтетических проверок

`test_receive_clock.py` сохранён в точном исполненном виде и читает эталонные входы из соседнего каталога `c-clock-20261129`. Этот каталог — входной layout проверки, а не каталог готового публичного пакета. В отдельной разрешённой рабочей копии разместите `receive_clock.py` и `test_receive_clock.py` в `clock-run-20261129`, а рядом создайте `c-clock-20261129` с двумя файлами:

- `zz_rust_adoption_stdio_consumer_windows_test.go` — полный исходный кандидат **до** замены DLL-константы, восстановленный из опубликованной v6 overlay и [clock-diagnostic.patch](../clock-diagnostic-20261129/clock-diagnostic.patch). Требуются 20 103 B и SHA-256 `4a3bd69e328a0c534473e2925f67ce5529db137066f1d948aab6cdefdd07a8a9`. Файл из `testdata/` этого пакета содержит новую DLL-константу и не заменяет данный эталон.
- [oracle-plan.json](../clock-diagnostic-20261129/oracle-plan.json) — 5 326 B и SHA-256 `5fd16df67039af7566ec591875a1a65097619e3b6dfda44db0356baeb6331569`.

После проверки обоих размеров и хешей запускайте из `clock-run-20261129`:

```text
python -B -m unittest -v test_receive_clock
```

Синтетические fixtures создаются под каталогом тестового файла. Дополнение описывает воспроизведение; оно не изменяет ранее исполненные тесты и не заявляет нового прогона.

## 7. Проверки и источники

Собственная проверка: 27 синтетических cases PASS; после удаления ненужного обязательного boot-ID поля повторены только три затронутые проверки. Контрпримеры охватывают bool/float/out-of-range/duplicate JSON, QPC pair и cross-kind reversals, Go origin reversal, точный рациональный conversion, signed zero crossing, невозможные stop reasons, ранний budget stop, sample cap, missing/duplicate clock, сохранение original closure, неправильные hashes/derivative/order, ослабленный closure predicate и продление deadline. Один промежуточный test-authoring `NameError` из-за неверного положения трёх строк исправлен; его результат не скрыт в local verification history. Native-тесты для этого не повторялись.

Независимый внутренний reviewer `/root/a_next_contract` прочитал полный frozen receiver и тесты, exact candidate/oracle, actual analysis и все четыре stdout. Он самостоятельно сверил 12 raw case mappings, QPC rational conversions, bindings, interleaved order, stop reasons и ограничения. Verdict — **PASS, без блокирующих замечаний**. Повторных native или synthetic запусков reviewer не делал; это внутреннее collaboration review, не внешнее одобрение.

**Источники**

1. [analysis.json](analysis.json): actual data-only receiving, raw case pairs, exact rational values, original closure и ограничения.
2. [Опубликованный clock candidate/oracle](../clock-diagnostic-20261129/README.md) и [oracle-plan.json](../clock-diagnostic-20261129/oracle-plan.json): заранее заданные placement, thresholds, budgets и границы исторического вывода.
3. [01 Go stdout](captures/01-go.stdout.txt), [02 Rust stdout](captures/02-rust.stdout.txt), [03 Rust stdout](captures/03-rust.stdout.txt), [04 Go stdout](captures/04-go.stdout.txt): полные исходные receipts и terminal lines.
4. [Точный публичный Source capsule](../../source-capsule-3ebe/README.md): production identity и воспроизводимые Source bytes; fresh reconstruction/build/receiving evidence оформляет основной packet.
