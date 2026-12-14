# C и Reader, локальные проверки Windows 14 декабря 2026 года

[Проверки](#checks) · [Сравнение](#comparison) · [Часы](#clocks) · [Источники](#inputs) · [Reader](#reader) · [Повторение](#repeat) · [Границы замены Go](#substitution)

<a id="checks"></a>
## Проверки

Оба исходных дерева собраны на Windows amd64 с Go 1.27.5. Для `go build ./...` и `go vet ./...` использовали `CGO_ENABLED=0`. Обе команды завершились успешно в каждом дереве. Исходники и результаты относятся к указанным коммитам. Эти проверки не покрывают две полные команды `go test` из проекта и установку Product. [Результаты](measurements.json) содержат исходные интервалы, коды выхода, количества закрытых команд и проверенных потоков, а также SHA-256 локальных протоколов. Закрытие процесса подтверждает завершение его работы независимо от успеха теста.

- [C, #631](https://github.com/applicate2628/mcp-local-hub/tree/a38a4f6deecfb91f8837638cec208501bcca7585/experiments/rust-process-owner) — `a38a4f6deecfb91f8837638cec208501bcca7585`. В Rust прошли 77 тестов владельца процессов и 23 теста внешнего интерфейса (FFI). С новыми release-сборками библиотеки и дочернего процесса выполнены `go vet .` и `go test -v -json -race -count=1 -p=1 -parallel=1 -timeout=120s .` в `ffi/go` с `CGO_ENABLED=1` (57 корневых тестов, 86 вложенных, без пропусков и ошибок).
- [Reader, #627](https://github.com/applicate2628/mcp-local-hub/tree/09dbdc7b63241a77854de9e3889a4421fd81c552/experiments/rust-anchored-read) — `09dbdc7b63241a77854de9e3889a4421fd81c552`. Все 13 локальных пакетов сверены с `Cargo.lock`. Прошли все 22 теста библиотеки.
- Во всех трёх пакетах Rust 1.100.0 с инструментами Microsoft прошли `cargo test --offline --locked -- --test-threads=1`, `cargo fmt --all -- --check` и `cargo clippy --offline --locked --all-targets -- -D warnings`.

<a id="comparison"></a>
## Сравнение

Четыре отдельных запуска `TestRustAdoptionStdioConsumer` на C в порядке Go, Rust, Rust, Go. Все 12 сценариев прошли. Встроенный обработчик HTTP и настоящий дочерний процесс через стандартные потоки вернули 264 корректных ответа JSON-RPC 2.0 с кодом HTTP 200, ожидаемым идентификатором и результатом `received` без ошибки. В каждом запуске проверены три сценария.

1. После отмены наблюдателей выполнены 64 запроса, затем явная остановка.
2. Последний ответ получен до естественного выхода процесса.
3. После одного ответа отменён контекст времени жизни. Только здесь зафиксирован `context.Canceled`.

Коды исходного дочернего процесса 1, 0, 1 повторились во всех четырёх запусках. Нулевой код требовался для естественного выхода. В двух остальных случаях проверялись известный исход и причина завершения. Сами четыре тестовых процесса вернули 0. Проверены исходная идентичность процесса, отсутствие активных процессов в Job, все восемь сигналов завершения, закрытие шести файлов, повторное получение того же результата остановки и соблюдение исходного срока. Go проверяет завершение членов Job и известный учёт, Rust проверяет завершение исходного Job.

**Таблица 1.** Медианы в миллисекундах по двум запускам каждого варианта, с учётом нулей. Для двух значений медиана равна полусумме. Интервал запросов охватывает все запросы сценария. Остановка измерена до последней проверки срока после проверки исходных ресурсов. Границы интервалов заданы в [измерителе](../c-source/sources/comparison_stdio_windows_test.go.in) с [уточнениями](#inputs).

| Сценарий | Владелец | Старт | Запросы | Остановка | Весь сценарий |
| --- | --- | ---: | ---: | ---: | ---: |
| 1 | Go | 110.74695 | 106.42915 | 50.73560 | 267.91170 |
| 1 | Rust | 43.68165 | 11.75555 | 12.64540 | 68.08260 |
| 2 | Go | 98.03500 | 3.18835 | 18.41465 | 119.63800 |
| 2 | Rust | 46.26850 | 0.26495 | 11.56265 | 58.09610 |
| 3 | Go | 52.25455 | 4.98250 | 50.82405 | 108.06110 |
| 3 | Rust | 39.55200 | 0.27690 | 12.40565 | 52.23455 |

В сценарии 1 две серии запросов Go заняли 12.6863 и 200.1720 мс. Такой разброс и два повтора на вариант не позволяют обобщать разницу медиан. Основным путём остаётся Go. Rust экспериментален.

<a id="clocks"></a>
## Часы

В обоих исполняемых файлах `go tool objdump` подтвердил порядок чтений в строках 253–261 измерителя. Внешние монотонные отсчёты Go охватывают пару вызовов Windows QueryPerformanceCounter (QPC). Внутри пары сохранены `time.Now()`, все запросы и `time.Since(rpcStarted)`. По коду Go 1.27.5 для Windows amd64 в `src/time/time.go`, `src/runtime/time_windows_amd64.s` и `src/runtime/sys_windows_amd64.s` оба монотонных пути читают `_INTERRUPT_TIME` и умножают значение на 100 для перевода в наносекунды.

**Таблица 2.** Все четыре нулевых измерения Go. Внешние отсчёты Go тоже совпали. Частота QPC равна 10 000 000 Гц, поэтому разность отсчётов в тактах делится на 10 для перевода в микросекунды.

| Запуск | Сценарий | Такты QPC | Интервал QPC, мкс |
| --- | ---: | ---: | ---: |
| 1, Go | 2 | 3390 | 339.0 |
| 1, Go | 3 | 3957 | 395.7 |
| 3, Rust | 2 | 3605 | 360.5 |
| 3, Rust | 3 | 3423 | 342.3 |

После завершения каждого запуска 32 соседние пары чтений QPC дали медиану в один такт. Максимумы составили 3, 57, 2 и 2 такта по порядку запусков. Измеренный интервал QPC включает чтения часов Go. Накладные расходы не вычитались. В этих четырёх случаях запрос успел завершиться между одинаковыми отсчётами Go. По этим данным нельзя установить точный шаг часов, объяснить семь прежних нулей или восстановить шесть [отсутствующих оригиналов C3](../c-source/verification.json).

<a id="inputs"></a>
## Исходные данные C

1. Сверены [исходные данные C4](../c-source/README.md) и [контрольные суммы](../c-source/verification.json). Из 13 файлов `postimages` для опыта сверены 12. Взята текущая версия `ffi/go/bridge_windows.go` из C. Для библиотеки с опцией `comparison-root-wait` использованы версии C4 `ffi/Cargo.toml` и `ffi/src/lib.rs` и команда `cargo build --offline --locked --target x86_64-pc-windows-msvc --release --features comparison-root-wait` из каталога FFI. Это отдельная экспериментальная сборка.
2. Восемь файлов Go из карты C4 с исключением `bridge_windows.go`, `comparison_root_windows_test.go` и `comparison_create_error_windows_test.go` подключены через `-overlay`. В [измерителе](stdio.patch) заменён `comparisonSourceCommit` на текущий C. Перед обходом файлов добавлена проверка `len(owner.files) != 6` с вызовом `t.Fatalf("expected six owned files, got %d", len(owner.files))`. В последней проверке срока исходный `time.Now()` сохранён как `verifiedAt`. Добавлен показатель `verified_stop_ns` со значением `verifiedAt.Sub(stopStarted).Nanoseconds()`. Во всех 12 случаях он совпал с более ранним `stop_ns` при доступной точности.
3. Использованы относительные пути к корню C и `experiments/rust-process-owner/ffi/go` в `go.work`, `CGO_ENABLED=1`, `GOMAXPROCS=2`, `GODEBUG=asynctimerchan=0` и `go test -c -buildvcs=false -mod=readonly -p=2 ./internal/daemon`. Дочерний файл собран без подмен. Обеим сборкам ведущего процесса заданы `-overlay`, `-tags=c631_compare` и значение текущего коммита через `-X mcp-local-hub/internal/buildinfo.commit`. Вторая дополнительно получила тег `c631_rust_arm`. Две ранние попытки сборки Go завершились ошибкой из-за абсолютного пути и отсутствия `github.com/kr/text@v0.2.0` в автономном кеше. Успешная сборка использовала локальный файловый прокси.
4. Каждый запуск использовал собственный пустой каталог, проверенные образы, `-test.run=^TestRustAdoptionStdioConsumer$ -test.v=true -test.count=1 -test.timeout=180s`. Для каждого подтверждены завершение всех пяти команд, закрытие ресурсов, десять потоков вывода и четыре карты по 573 файла.

**Таблица 3.** Контрольные суммы SHA-256 для сверки нового опыта.

| Объект | SHA-256 |
| --- | --- |
| Измеритель | `bed9b2d0019ddef2b4b9c70c8feae6d12ca72bc4ef373befdf3ff76f7c6bd053` |
| Библиотека сравнения | `ae0499e2506da9d5cdf2b8fcbe74a72fa6a71e98995b6974985d629774a48859` |
| Дочерний файл | `d34e795816c71d849ad7db0d271547d6be019fec549732dbca1a306249c8a677` |
| Ведущий файл Go | `6b6cedd0aae3ffa49eb521b8a4b67e4191e0693e011e70b0c7802dd2b5805d9d` |
| Ведущий файл Rust | `3ef7b0afb5288b4297c8bf30df47f0267b3b26e34c48e303c44bbaf9ab38173a` |
| Сводка локальной проверки `comparison-receiving.json` | `e225eeb6a3797038b09765f2fc2830de21da30cb540fb31c8035543b55407d03` |

Открыты естественные сбои чтения метаданных, `FreeLibrary` и сочетаний ошибок очистки. Предыдущая ошибка Windows 5 при замене `receipt.json.pending` остаётся неуспешным запуском. Проверка реального отличающегося короткого пути 8.3 была пропущена.

<a id="reader"></a>
## Reader

На одном и том же дереве сравнили [Go](https://github.com/applicate2628/mcp-local-hub/blob/09dbdc7b63241a77854de9e3889a4421fd81c552/internal/api/state_read_beneath_root_windows.go) и [Rust](https://github.com/applicate2628/mcp-local-hub/blob/09dbdc7b63241a77854de9e3889a4421fd81c552/experiments/rust-anchored-read/src/lib.rs) в пределах общего контракта. [Программа Go](main.go.in) вызывает `ReadStateFileBeneathRootNoFollow`, [программа Rust](main.rs.in) вызывает `read_verified`. Обе получают обычный абсолютный корень Windows, два компонента пути и обязательный SHA-256 при лимите 1 МиБ. Байт с индексом *i* от нуля равен остатку от деления *i* на 256. Данные синтетические. Отдельный файл размером 1 МиБ плюс 1 байт служит для проверки отказа.

Запущены восемь отдельных процессов. Для 4 КиБ порядок Go, Rust, Rust, Go. Для 1 МиБ порядок обратный. В каждом процессе четыре прогрева и 40 измеряемых вызовов. Все 352 результата побайтово совпали с ожидаемыми. После измерений каждый процесс проверил три отказа — заранее отменённый вызов, неверный digest и превышение лимита. Все 24 проверки получили ожидаемую категорию. Дополнительно Go проверил `errors.Is(err, context.Canceled)`, Rust проверил отсутствие ошибок очистки.

**Таблица 4.** QPC охватывает один вызов функции, включая чтение и проверку хеша. Сверка возвращённых байтов и освобождение буфера идут после второго отсчёта. Медиана — полусумма значений 40 и 41 в отсортированных 80 отсчётах. Значение p95 — 76-й отсчёт от единицы. Для перевода тактов в микросекунды применено правило из [таблицы 2](#clocks).

| Объём | Владелец | Медиана, мкс | p95, мкс | Минимум–максимум, мкс | Пики до чтений, КиБ | Пики после чтений, КиБ |
| --- | --- | ---: | ---: | ---: | ---: | ---: |
| 4 КиБ | Go | 116.65 | 365.9 | 97.2–412.7 | 8404, 8356 | 8608, 8456 |
| 4 КиБ | Rust | 270.15 | 434.9 | 97.5–491.4 | 4300, 3832 | 4336, 3876 |
| 1 МиБ | Go | 2079.9 | 2601.3 | 1315.3–2992.9 | 9436, 9448 | 14920, 14968 |
| 1 МиБ | Rust | 2075.1 | 2558.2 | 1437.1–2807.1 | 4860, 4856 | 5932, 5928 |

Один КиБ равен 1024 байтам, один МиБ равен 1 048 576 байтам. В двух последних столбцах [таблицы 4](#reader) приведены оба процесса каждого варианта в порядке запуска. Windows `K32GetProcessMemoryInfo` возвращает максимум рабочего набора всего текущего процесса до момента опроса (`PeakWorkingSetSize`). Первый опрос сделан после подготовки ожидаемых байтов и хеша, второй — после 44 чтений до проверок ошибок. Начальные пики уже различаются. Go подключает пакет API, Rust — отдельную библиотеку. Нагрузку на машине и файловый кеш не изолировали. Сравнение не устанавливает размер выделений отдельной функции или выигрыш для Product. Резервные копии до 16 МиБ, пустой digest, причины отмены и преобразование ошибок между языками по-прежнему требуют самостоятельной проверки.

<a id="repeat"></a>
## Повторение

В [подготовщике](prepare.py) собраны команды и входы для нового опыта на Windows amd64. Он формирует файлы заданий, работу процессов ведёт существующий [владелец](../../../../../scripts/acceptance/windows/native_compiler/run_wave_commands_v2.py). В исходных замерах использовался локальный вариант этого владельца. Версия из GitHub получает явные пути инструментов, создаёт собственные кеши и требует отдельный каталог на каждый запуск. Поэтому новая сборка библиотеки и двух ведущих программ C объединена в одно задание. Исторические неуспешные попытки не повторяются. Подготовка входов сверена с фактическими исходниками измерений, проверка протоколов выполнена на закрытых запусках. Новый полный цикл через этот подготовщик отдельно не выполнялся.

В чистой сессии разработчика Microsoft Visual C++ задайте абсолютные пути к Python 3.15, Git, Go 1.27.5, GCC и Cargo 1.100.0 в переменных `$Python`, `$Git`, `$Go`, `$Gcc`, `$Cargo`. Используйте отдельный временный каталог вне диска C, укажите его в TEMP и TMP. В `$Proxy` укажите каталог локального файлового прокси Go с зависимостями трёх модулей Go. В `$CargoHome` укажите подготовленный автономный кеш Rust с пакетами из трёх Cargo.lock. В `$Review` укажите корень дерева #664, в `$CSource` и `$ReaderSource` — чистые деревья коммитов из [раздела проверок](#checks). Для `$COut` и `$ReaderOut` нужны новые каталоги вне исходников. `$COut` должен быть на том же томе, что и `$CSource`, для относительных путей в go.work.

### Подготовка зависимостей

Предыдущий локальный кеш не нужен. Для первой загрузки нужен обычный доступ к доверенному прокси Go и реестру Cargo с проверкой контрольных сумм. Пусть `$CacheRoot` задаёт новый каталог вне исходников и диска C. В двух корнях приложения есть `go.mod` и `go.sum`, в `ffi/go` только `go.mod`. Локальная замена `third_party/gofrs-flock` входит в оба дерева приложения. Версия `github.com/kr/text` взята из обоих `go.mod`. В трёх пакетах Rust версии зафиксированы своими `Cargo.lock`.

```powershell
$ErrorActionPreference = 'Stop'
[void](New-Item -ItemType Directory -Path $CacheRoot)
$env:GOPATH = Join-Path $CacheRoot 'go'
$env:GOMODCACHE = Join-Path $CacheRoot 'modules'
$env:GOCACHE = Join-Path $CacheRoot 'build'
$env:GOWORK = 'off'
$env:GOTOOLCHAIN = 'local'
$Native = Join-Path $CSource 'experiments\rust-process-owner'
$Ffi = Join-Path $Native 'ffi'
$Reader = Join-Path $ReaderSource 'experiments\rust-anchored-read'
foreach ($Dir in @($CSource, (Join-Path $Ffi 'go'), $ReaderSource)) {
    & $Go -C $Dir mod download
    if ($LASTEXITCODE -ne 0) { throw 'Go module download failed' }
    if ($Dir -eq $CSource) {
        & $Go -C $Dir mod download 'github.com/kr/text@v0.2.0'
        if ($LASTEXITCODE -ne 0) { throw 'Missing indirect Go dependency' }
    }
    & $Go -C $Dir mod verify
    if ($LASTEXITCODE -ne 0) { throw 'Go module verification failed' }
}
$Proxy = Join-Path $env:GOMODCACHE 'cache\download'
$CargoHome = Join-Path $CacheRoot 'cargo'
$env:CARGO_HOME = $CargoHome
foreach ($Dir in $Native, $Ffi, $Reader) {
    & $Cargo fetch --locked --manifest-path (Join-Path $Dir 'Cargo.toml')
    if ($LASTEXITCODE -ne 0) { throw 'Cargo dependency fetch failed' }
}
```

Перед сборкой убедитесь, что оба дерева остались чистыми. Проверка на Windows заполнила пустой кеш Go из файлового прокси. Все три проверки модулей прошли. Совпали все 59 файлов зависимостей замера C и 66 файлов замера Reader среди `.mod`, `.info` и `.zip`. Для трёх манифестов Cargo проверена автономная команда `fetch --locked --offline` на сверенном кеше. Скачивание из внешней сети этим запуском не проверялось.

### Подготовка и запуск измерений

Для C сначала восстановите 13 файлов в отдельном дереве `$C4` по [описанию C4](../c-source/README.md). Только к этой копии примените [дельту](stdio.patch). Перед применением сверьте SHA-256 файла сравнения с [эталоном](../c-source/verification.json). Контекст у дельты нулевой. Итоговый SHA-256 измерителя из [таблицы 3](#inputs) проверяет сам подготовщик.

```powershell
$Check = Join-Path $Review 'docs\modernization\verification\github-preservation-20261214\reader-checks'
$Plan = Join-Path $Check 'prepare.py'
$Owner = Join-Path $Review 'scripts\acceptance\windows\native_compiler'
$Tools = @('--owner', $Owner, '--git', $Git, '--go', $Go, '--cargo', $Cargo,
           '--cargo-home', $CargoHome, '--proxy', $Proxy)
function Invoke-MeasurementPython {
    & $Python -I -S -B @args
    if ($LASTEXITCODE -ne 0) { throw 'Inspect the original controller outcome' }
}
function Invoke-MeasurementSeries($Out, $Names) {
    $Runner = Join-Path $Out 'run_wave_commands_v2.py'
    Invoke-MeasurementPython $Runner 'build.json'
    Invoke-MeasurementPython $Plan samples --output $Out
    foreach ($Name in $Names) {
        Invoke-MeasurementPython $Runner ($Name + '.json')
        Invoke-MeasurementPython $Plan check --output $Out $Name
    }
}

$Patch = Join-Path $Check 'stdio.patch'
& $Git -C $C4 apply --check --unidiff-zero $Patch
if ($LASTEXITCODE -ne 0) { throw 'Unexpected C4 source' }
& $Git -C $C4 apply --unidiff-zero $Patch
if ($LASTEXITCODE -ne 0) { throw 'Check the C4 copy' }
Invoke-MeasurementPython $Plan prepare process --source $CSource --output $COut --c4 $C4 --cc $Gcc @Tools
Invoke-MeasurementSeries $COut @('01-go','02-rust','03-rust','04-go')

Invoke-MeasurementPython $Plan prepare reader --source $ReaderSource --output $ReaderOut @Tools
Invoke-MeasurementSeries $ReaderOut @('series')
```

Дождитесь исходного `root-receiving.json` перед чтением протокола и потоков. Команда `check` проверяет завершение и контрольные суммы. В выводе каждого ведущего процесса C смотрите `RUST_ADOPTION_RECEIPT` и `RUST_ADOPTION_CLOCK_DIAGNOSTIC`. В выводе каждой программы Reader за словом `ok` следуют вариант, число байтов, частота, два пика в байтах, SHA-256 содержимого и 40 интервалов в тактах. Метод расчёта указан в [таблицах 1](#comparison), [2](#clocks) и [4](#reader).

<a id="substitution"></a>
## Границы замены Go

PR #627 содержит эксперимент и свидетельства, а не производственный адаптер: это прямо задано в [README выбранного исходника](https://github.com/applicate2628/mcp-local-hub/blob/09dbdc7b63241a77854de9e3889a4421fd81c552/experiments/rust-anchored-read/README.md). Измерения выше не меняют этот контракт. При независимом чтении текущих исходников подтверждены следующие различия.

| Область | Реализация и оставшаяся проверка |
| --- | --- |
| Ошибка закрытия Reader | [Go сохраняет исходные объекты владения и запрещает последующие чтения в процессе](https://github.com/applicate2628/mcp-local-hub/blob/09dbdc7b63241a77854de9e3889a4421fd81c552/internal/api/state_read_beneath_root_custody_windows.go), даже если вызывающий код отбросил ошибку. В [Rust](https://github.com/applicate2628/mcp-local-hub/blob/09dbdc7b63241a77854de9e3889a4421fd81c552/experiments/rust-anchored-read/src/windows.rs) каждый `OwnedHandle` расходуется один раз, ошибки очистки возвращаются явно; эквивалентного барьера допуска всего процесса нет. Это препятствует прямой подстановке Rust вместо Go. |
| Полный контракт Reader | Измерен общий вариант с обязательным SHA-256 и лимитом 1 МиБ. Проверки Go для резервных данных до 16 МиБ и предварительного чтения без digest уже существуют; их перенос в Rust, причины отмены и преобразование ошибок требуют отдельного адаптера и ревью. |
| Выгрузка библиотеки C | [Go-мост](https://github.com/applicate2628/mcp-local-hub/blob/a38a4f6deecfb91f8837638cec208501bcca7585/experiments/rust-process-owner/ffi/go/bridge_windows.go) запрещает новые конструкторы после неудачной выгрузки и сохраняет объект библиотеки для явного повторного `Close`. Управляемые отказы проверены. Естественный `FreeLibrary(FALSE)`, его эффект на счётчик ссылок и естественные сочетания ошибок очистки этим срезом не установлены. |

Основным путём Product остаётся Go. Для отдельного решения о Rust нужны сохранение этих продуктовых контрактов, полные обязательные проверки и ревью конкретного адаптера.
