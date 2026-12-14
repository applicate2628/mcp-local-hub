# C: новая нативная серия и диагностика нулевых интервалов RPC

**29 ноября 2026 года: четыре новых запуска Go–Rust–Rust–Go получены с исходными владельцами процессов и потоков вывода.** Пакет связывает восстановленный Source3ebe, свежую Rust DLL, три Go-образа, неизменный опубликованный диагностический тест с одной заменой DLL SHA-256 и четыре отдельных запуска. Это новая полная серия; семь прежних нулевых отсчётов не переклассифицированы.

**Приёмник: CLOCK_QUALIFIED — 12 случаев, 264 RPC. В восьми новых однозапросных блоках Go вернул `rpc_ns=0`; в каждом из них Go-origin до/после совпал, а QPC измерил положительный охватывающий интервал.** Это подтверждает поведение часов именно в новых блоках; причины каждого из семи старых отсчётов остаются неустановленными. [Анализ](analysis.json), [контракт приёмника](RECEIVER.md).

## Содержание

- [1. Что именно запускалось](#1-что-именно-запускалось)
- [2. Восстановление источников и сборка](#2-восстановление-источников-и-сборка)
- [3. Фиксация образов и четырёх запусков](#3-фиксация-образов-и-четырёх-запусков)
- [4. Исходные владельцы и закрытие ресурсов](#4-исходные-владельцы-и-закрытие-ресурсов)
- [5. Два сохранённых отказа](#5-два-сохранённых-отказа)
- [6. Как читать измерения](#6-как-читать-измерения)
- [7. Воспроизведение и представление данных](#7-воспроизведение-и-представление-данных)
- [8. Границы результата и файлы пакета](#8-границы-результата-и-файлы-пакета)

## 1. Что именно запускалось

Производственный источник — commit `3ebe335a2f666a5279d7fafc31a6f4dc3feedff4`, tree `67c13b8fc1317b4fd60e3135a3eb8a376fe01817`: **3508 файлов, 57 144 526 байтов**. Публикационная рабочая копия #631 закреплена на `785c49dd2bc63a969318fe822b0b14652c25ce38`. Это разные роли: первый идентификатор относится к восстановленному и собранному исходному коду, второй — к существующей ветке, в которую добавляется этот пакет свидетельств. Полная новая вершина ветки не объявляется квалифицированной этими проверками. [1, 2]

Существующий v6 consumer и [опубликованная QPC-диагностика](../clock-diagnostic-20261129/) сохранены. QPC — Windows QueryPerformanceCounter, счётчик для измерения интервалов; частоту сообщает QueryPerformanceFrequency. В новом тестовом файле изменена только константа `rustAdoptionDLLSHA`, чтобы она указывала на свежую принятую библиотеку. Размер остался **20 103 B**; SHA-256 нового файла — `f262cf8691925242489097814760792dca6abcbc402dfce03e4c55a6fd56f571`. Исходный кандидат имел SHA-256 `4a3bd69e328a0c534473e2925f67ce5529db137066f1d948aab6cdefdd07a8a9`. [2]

Каждый запуск выполняет три случая: `healthy-after-canceled-observers` с 64 RPC, `final-reply` с одним RPC и `lifetime-cancel` с одним RPC. RPC означает запрос–ответ по стандартным потокам дочернего процесса. В одном запуске получается 66 RPC. Для всей новой серии это 12 случаев и 264 RPC, когда приёмник подтверждает все четыре capture. Новая серия не повторяет исторические семь отдельных нулевых отсчётов с прежними образами. [2, 3]

## 2. Восстановление источников и сборка

Исторический физический v6 root не использован. Источник восстановлен из уже опубликованной [капсулы Source3ebe](../../source-capsule-3ebe/): public base `62c853e8a9e9b2817f5fcaf15018450b76798690`, точный binary patch и полный список Git blobs. Подготовитель применяет patch в отдельном object store/private index, требует точный `write-tree`, затем материализует обычные файлы. Производственный Source не содержит Git administration. [1, 2]

Существующий `verify_capsule.py` проверяет десять членов капсулы, raw commit и соответствие inventory целевому Git tree. Новый [verify_materialized_source.py](helpers/verify_materialized_source.py) дополняет его полным перечислением фактически материализованных файлов и проверкой байтов каждого blob. Ошибка перечисления прерывает проверку. Это разные проверки; новый helper не подменяет существующий checker капсулы. [1, 2]

В Source3ebe присутствуют все 64 Rust-пути, сопоставленные в [опубликованной карте исходников native DLL](../full-a217-review/native-dll-source-map.json). Совпадение исходников позволяет собрать новый артефакт, но не доказывает побайтовое воспроизведение старой DLL. Производственный источник при сборке не изменён. [1, 2]

Для Cargo использованы два конкретных архива из установленного read-only registry. Они сначала проверены по lock SHA-256, затем как данные извлечены в новую разрешённую область. [prepare_offline_cargo_vendor.py](helpers/prepare_offline_cargo_vendor.py) не запускает Cargo или package code: он проверяет оба архива до записи, применяет стандартный `tarfile` с `filter="data"`, проверяет полный результат и создаёт Cargo `.cargo-checksum.json`. Свои каталоги и метаданные создаёт заново; частичный результат при отказе сохраняет. [2]

**Таблица 1. Полный набор внешних Cargo-пакетов.** Два остальных lock entry — локальные owner crates.

| Пакет | Архив, B | SHA-256 |
|---|---:|---|
| `windows-sys 0.61.2` | 2 517 186 | `ae137229bcbd6cdf0f7b80a31df61766145077ddf49416a728b02cb3921ff3fc` |
| `windows-link 0.2.1`, зависимость windows-sys | 6 133 | `f0805222e57f7521d6a62e36fa9163bc891acd422f971defe97d64e70d0a4fe5` |

Сборка выполнена установленными Rust/Cargo 1.100.0. Принятая DLL собрана явным bundled `rust-lld.exe` с SHA-256 `9f3aa9de13df67e33628e552f0560d72923b45d7c9f81f9f3cd2b8191f3c8e62`; новый target отделён от первой неуспешной попытки с MSVC linker. `CARGO_TARGET_X86_64_PC_WINDOWS_MSVC_LINKER` выбирает этот executable, `CARGO_ENCODED_RUSTFLAGS=-Clinker-flavor=lld-link` выбирает его Windows driver. В точном rustc commit `0ef1bc386059596dada8fb65b50425aab2ea637a` этот выбор сохраняет автоматическое обнаружение MSVC/Windows SDK library environment. Приёмка самого запуска подтверждена отдельно исходным владельцем; поддержка параметра сама по себе не доказывает закрытие Job. [2, 4]

```text
<pinned-cargo> --config <cargo-home>/config.toml build --manifest-path <source>/experiments/rust-process-owner/ffi/Cargo.toml --package mcphub-owner-ffi-spike --release --locked --offline --target x86_64-pc-windows-msvc --jobs 2 -vv
```

Go validator собран из того же Source3ebe и проверил PE-библиотеку с профилем `owner-v1-members-v1-borrow-v1`. PE — формат Windows исполняемых файлов и DLL. Identity содержит 18 требуемых exports, machine `34404` (`0x8664`, AMD64), свежую SHA-256 и Source3ebe как идентификатор Go-host source. Само формирование identity не доказывает происхождение Rust DLL; оно связано с отдельно принятой сборкой. [2]

## 3. Фиксация образов и четырёх запусков

**Таблица 2. Образы и входные данные новой серии.**

| Роль | Байты | SHA-256 |
|---|---:|---|
| Общий unmarked helper и Go host, одинаковые байты | 18 820 096 | `6cdf3efe3d5d469dc6dd66f27deaa5734276d75a1d75bac4857778b8b66e30ca` |
| Rust-marked Go host | 18 821 120 | `3f1eab6d896471599b99999d728029aa4cbe0d30098d7b0f9e5855eeaed20a68` |
| Принятая Rust DLL | 192 000 | `3d26489a3a8e8e809fbff984a16f84aa8e30cd943da0025f150a7d6ecff05944` |
| Identity JSON | 547 | `77e1d72c048a7c600c2157fef41f447a4dea30b10a5fee017a8205bc1cd0d218` |
| Исходный frozen manifest | 6 810 | `dedce99d70a96578c20ac9953559d9e91bcfe30d1334e566b7f48ff193c650ae` |

Все три Go-образа собраны из `./internal/daemon`, без дополнительных build tags, с `CGO_ENABLED=0`, установленным Go `go1.27.4 windows/amd64`. Образы helper и Go host не несут Rust mark; Rust host имеет дополнительный `internal/buildinfo.rustOwnerSHA256` со свежей DLL SHA-256. Общий commit mark — Source3ebe. У обоих host рядом одинаковые `mcphub-owner.dll` и `mcphub-owner-identity.json`; общий helper один на всю серию. [2]

Сборки используют `-buildvcs=false -mod=readonly -p=2` и ранее известный закрытый module cache после `go mod verify`. Настройки `GOENV=off`, `GOWORK=off`, `GOTOOLCHAIN=local`, `GOPROXY=off`, `GOSUMDB=off` и фактически использованные cache-роли сохранены в execution receipt. Новой постоянной среды нет. Все новые writable artifacts и temporary paths находятся в разрешённой рабочей области. [2]

До первого запуска закреплены восемь артефактов, девять файлов Go release — восемь исходных файлов и `VERSION` — и четыре конфигурации. Все восемь текстов и VERSION совпали по размеру, SHA-256 и Git blob с независимыми официальными исходниками Go commit `7b2881024c95a11ddb86663a616340aa3a88b67f`. Их связь с `time.Now`, монотонной частью Go Time и Windows InterruptTime подробно разобрана в [отдельной записке](go-clock-source-note.md). [2, 5]

Порядок — `01-go`, `02-rust`, `03-rust`, `04-go`. Для каждого выделен собственный пустой case root. Запускался непосредственно host `mcphub.exe`:

```text
-test.run=^TestRustAdoptionStdioConsumer$ -test.v=true -test.count=1 -test.timeout=180s
```

Это plain Go verbose stdout, а не `go test -json`. Бюджеты сохранены: внешний work 190 s, Go test 180 s, внешний cleanup 10 s. Внутренний host stop 2 s, natural drain 5 s и observer 10 s не продлеваются этой публикацией. После четырёх запусков отдельно проверены полный Source, overlay, все восемь artifacts, девять Go files и четыре configs; их байты сохранились. [2, 3]

## 4. Исходные владельцы и закрытие ресурсов

**Таблица 3. Все включённые кампании: 20 кампаний, 84 команд, 168 исходных потоков вывода.** В счётчик команд входят отдельные HEAD/input/preparation проверки. 18 кампаний имеют PASS/CLOSED, две — сохранённый FAIL/CLOSED.

| Кампания | Команды / потоки | Исходный результат | Время controller, s |
|---|---:|---|---:|
| `c_tool` | 4 / 8 | PASS/CLOSED | 1.469800 |
| `c_versions` | 4 / 8 | PASS/CLOSED | 4.855453 |
| `c_buildinputs` | 4 / 8 | PASS/CLOSED | 0.299801 |
| `c_helperstage` | 3 / 6 | PASS/CLOSED | 0.232293 |
| `c_sourceprep` | 3 / 6 | FAIL/CLOSED | 0.695200 |
| `c_sourceprep_v2` | 7 / 14 | PASS/CLOSED | 11.029647 |
| `c_vendor` | 6 / 12 | PASS/CLOSED | 1.020000 |
| `c_rustbuild` | 4 / 8 | FAIL/CLOSED | 12.672467 |
| `c_rustdiag` | 4 / 8 | PASS/CLOSED | 0.865231 |
| `c_validatorbuild` | 8 / 16 | PASS/CLOSED | 5.680397 |
| `c_lldbuild` | 7 / 14 | PASS/CLOSED | 4.584230 |
| `c_dlladmit` | 4 / 8 | PASS/CLOSED | 0.472251 |
| `c_bind` | 5 / 10 | PASS/CLOSED | 0.653194 |
| `c_imagesbuild` | 8 / 16 | PASS/CLOSED | 30.002230 |
| `c_freeze` | 2 / 4 | PASS/CLOSED | 0.530641 |
| `consumer-01-go` | 2 / 4 | PASS/CLOSED | 1.048967 |
| `consumer-02-rust` | 2 / 4 | PASS/CLOSED | 0.986086 |
| `consumer-03-rust` | 2 / 4 | PASS/CLOSED | 1.024811 |
| `consumer-04-go` | 2 / 4 | PASS/CLOSED | 1.171076 |
| `c_postcheck` | 3 / 6 | PASS/CLOSED | 0.887180 |

Для каждой команды сохранены исходный process owner, reaping, active-zero, закрытие native handles, завершение и join двух исходных readers, EOF, pipe/capture close и равенство прочитанных/сохранённых байтов. Для исходных controllers сохранены reaping и закрытие их captures. Единственное принудительное завершение Job относится к **первой MSVC-сборке** и остаётся причиной её отказа. Четыре измерительных запуска и принятая LLD-сборка завершились без принудительного Job termination. Независимое закрытие внешней RDC shell этими квитанциями не заявляется. [2]

Внешние 168 потоков не следует складывать с внутренними ресурсами теста. Во внутренней серии каждый из 12 случаев сохраняет `files_closed=6` и `owned_completion_signals_received=8`; если все случаи приняты, это 72 файловых закрытия и 96 полученных сигналов. Они относятся к внутреннему протоколу host/helper. [3]

Внутреннее условие дерева процессов сохраняет исходную дизъюнкцию `original_job_exited || (members_exited && accounting_known)`. Go и Rust могут удовлетворять разным её ветвям. У здорового и lifetime-cancel случая исходный child exit code может различаться по arm; final-reply требует нулевой выход. Пакет сохраняет raw поля и не заменяет все варианты одной искусственно одинаковой квитанцией. [3]

## 5. Два сохранённых отказа

**Первый подготовитель.** Windows PowerShell не распознал `Get-FileHash`. Исходная команда закончилась с exit 1, Job и readers закрылись без принудительного termination. Публикуется точный старый [PS v1](helpers/prepare_public_source.v1.ps1), его исходная receipt SHA-256 и [проекция stderr](preparation/sourceprep_v1_stderr.projected.txt). Минимальная следующая версия использует .NET SHA-256 для той же проверки байтов; остальной маршрут сохранён. [2]

**Первая MSVC-сборка.** Cargo сообщил успешную release-сборку за 2.17 s и вернул 0, но первоначальный Job не завершился самостоятельно в прежнем cleanup-интервале. Контроллер применил termination и сохранил FAIL/CLOSED. Полученные DLL/PDB не допускались в тестовую серию. Последующая диагностика подтвердила неизменность Source и наличие PDB, однако PID/image оставшегося процесса не были установлены. Установленные `mspdbsrv.exe` и `vctip.exe` остаются возможными объяснениями, а не установленной причиной. [2]

Принятая повторная сборка использовала другой закреплённый linker и новый Cargo target. Она имеет собственный PASS/CLOSED, собственную DLL SHA-256 и последующую PE-admission. Её успех не переименовывает первую попытку и не устанавливает, какой процесс удерживал её Job. [2, 4]

## 6. Как читать измерения

**Таблица 4. Восемь новых нулевых Go RPC-блоков.** Для всех строк `rpc_ns=0` и Go-origin span равен нулю; QPC frequency — 10 000 000 Hz. Интервалы ниже охватывают RPC-блок и вложенные чтения часов, поэтому не объявляются чистой длительностью одного RPC.

| Запуск | final-reply, QPC ns | lifetime-cancel, QPC ns |
|---|---:|---:|
| `01-go` | 286900 | 199600 |
| `02-rust` | 247400 | 238800 |
| `03-rust` | 275600 | 209900 |
| `04-go` | 361300 | 291300 |

Переходные пробы дали 39/44/37/39 наблюдений и завершились по `qpc_budget`. Ошибок QPC и обратного движения не обнаружено; все 128 пустых Go Now/Since проб дали ноль. Самостоятельная boot identity из OS/uptime metadata не установлена. [Полный анализ](analysis.json).

Точные пары Go-origin/QPC, частота QPC, стоимость чтения, наблюдения переходов и проверка контракта находятся в отдельном receiver analysis. Полные исходные consumer stdout сохранены в [captures](captures/), а их размеры/SHA-256 связаны с original commands. QPC-диагностика добавляет обращения к часам и нагрузку; времена отмены и полного случая нельзя считать прежними неизменёнными измерениями. [3, 5]

Механизм установленного Go clock можно проследить по исходникам и exact native file hashes. Для нового случая одновременные равные Go-origin значения и положительный QPC-интервал позволяют различить отсутствие движения этого Go clock от нулевой длительности работы. Это утверждение относится к новому наблюдению и его проверенным границам. Оно не восстанавливает индивидуальные входы и одновременные счётчики семи исторических отсчётов. [3, 5]

Не вычитается стоимость чтения QPC, не объявляется универсальная величина clock quantum, не делается вывод об ускорении Rust. Четыре последовательных запуска на одном наблюдавшемся Windows 11 build 26100 / AMD64 не являются оценкой производительности для других систем, boot states или нагрузок. Детальные распределения носят описательный характер. [3, 5]

## 7. Воспроизведение и представление данных

Путь восстановления: существующая публичная капсула → два подготовителя и materialized-source verifier → два pinned Cargo archive как directory source → отдельная принятая LLD-сборка → validator/identity → одна замена DLL SHA в overlay → три Go-образа → frozen manifest → четыре исходных owner-controlled команды → postcheck. Каждая стадия с subprocess выполняется под прежним `run_wave_commands_v2.py` и прежним guard, а data-only helpers не создают собственный процессный контроллер. [1–3]

Публичный `execution-receipt.json` — **семантическая JSON-проекция**: машинные префиксы в ключах и значениях заменены ролями, включая вложенные escaped argv. Точное исходное представление receipt восстановлено с CRLF и сверено с SHA-256 исходного root receiving. Размер и SHA-256 оригинала записаны отдельно от размера/хэша публичного файла. Config bytes также восстановлены против original config SHA-256. Роль не является готовым абсолютным путём для запуска: исполнитель подставляет свои заранее принятые пути. [2]

Подготовительные текстовые captures имеют обозначение `.projected.txt` и нормализованный LF; их оригинальные bytes/SHA-256 сохранены в capture bindings. Consumer stdout/stderr и identity JSON публикуются точными исходными байтами. Original flags `consumer_runs_performed=false` в **предварительном frozen manifest**, а также `build_performed=false`/`runtime_qualification_performed=false` в **data-only source checker** сохраняют свою исходную область и момент наблюдения; они не описывают всю последующую кампанию. [2, 3]

## 8. Границы результата и файлы пакета

Этот пакет не квалифицирует Reader #627, все условные a217 findings, весь актуальный head #631, внедрение Rust в продукт или сравнительное ускорение. Семь старых нулевых отсчётов сохраняют индивидуально неустановленную причину. Не восстанавливаются неизвестные исторические physical roots, расширенные caches и raw captures других удерживаемых работ. Пакет фиксирует конкретную новую серию и её источники. [1–5]

**Таблица 5. Свидетельства.**

| Файл | Назначение |
|---|---|
| [execution-receipt.json](execution-receipt.json) | Все исходные configs/receipts/root receiving, раздельные original SHA-256 и прозрачная проекция |
| [source-applicability.json](source-applicability.json) | Капсула, exact helper/overlay pins, зависимости, инструменты, DLL/images, postchecks |
| [frozen-inputs.json](frozen-inputs.json) | Проекция предварительного manifest и его исходная identity |
| [mcphub-owner-identity.json](mcphub-owner-identity.json) | Точные 547 байтов validator output |
| [result-state.json](result-state.json) | Состояние native arms и приёмника часов без смешения границ |
| [analysis.json](analysis.json), [RECEIVER.md](RECEIVER.md) | Точные пары счётчиков, рациональные преобразования, распределения и контракт приёмника |
| [receive_clock.py](receive_clock.py), [test_receive_clock.py](test_receive_clock.py), [verification-summary.json](verification-summary.json) | Принятый receiver, его проверки и независимое внутреннее ревью |
| [go-clock-source-note.md](go-clock-source-note.md) | Исходники установленного Go clock, обозначения, вычисления и ограничения |
| [testdata](testdata/), [helpers](helpers/) | Точная новая overlay и реально использованные подготовители |
| [captures](captures/), [preparation](preparation/) | Исходные consumer captures и обозначенные проекции подготовки |
| [artifact-bindings.json](artifact-bindings.json) | Размеры/SHA-256 всех файлов пакета; manifest исключён из самоссылки |

### Источники

1. [Опубликованная Source3ebe capsule](https://github.com/applicate2628/mcp-local-hub/blob/785c49dd2bc63a969318fe822b0b14652c25ce38/experiments/rust-process-owner/ffi/verification/stdio-consumer-2026-11-26/source-capsule-3ebe/README.md) и [native source map](../full-a217-review/native-dll-source-map.json).
2. [Original receiving](execution-receipt.json), [source applicability](source-applicability.json), [frozen inputs](frozen-inputs.json) и связанные captures этого пакета.
3. [Опубликованный диагностический контракт](../clock-diagnostic-20261129/), точная [исполненная overlay](testdata/zz_rust_adoption_stdio_consumer_windows_test.go), [новые captures](captures/) и [result-state](result-state.json).
4. [Rust 1.100 exact linker implementation](https://github.com/rust-lang/rust/blob/0ef1bc386059596dada8fb65b50425aab2ea637a/compiler/rustc_codegen_ssa/src/back/linker.rs), [Command::Lld](https://github.com/rust-lang/rust/blob/0ef1bc386059596dada8fb65b50425aab2ea637a/compiler/rustc_codegen_ssa/src/back/command.rs), [LLD Windows support](https://lld.llvm.org/windows_support.html).
5. [Установленный Go clock: exact source analysis](go-clock-source-note.md), с отдельными ссылками на первичные Go/Microsoft источники.
