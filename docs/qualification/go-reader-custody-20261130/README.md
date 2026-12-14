# Go Reader: сохранение владельцев при неподтверждённом закрытии

**Результат 30 ноября 2026: адресная native-приёмка v2 — PASS в обычном режиме и с `test_state_path_env`.** Проверена композиция исходного #627 `1edc1eed990990f73e6a3bc586f7e9449a4c5a13` и точного пятифайлового patch v2. Новое поведение относится к двум существующим Windows Go Readers. Go остаётся основным путём, Rust — экспериментальным; прежние результаты Rust сохраняют свою область.

## Содержание

1. [Причина и изменение](#1-причина-и-изменение)
2. [Точные исходники и история review](#2-точные-исходники-и-история-review)
3. [Что действительно выполнено](#3-что-действительно-выполнено)
4. [Получение результатов и закрытие ресурсов](#4-получение-результатов-и-закрытие-ресурсов)
5. [Воспроизведение](#5-воспроизведение)
6. [Границы результата](#6-границы-результата)
7. [Карта свидетельств](#7-карта-свидетельств)

## 1. Причина и изменение

Прежний Windows Reader мог повторно обратиться к числовому handle после неудачного промежуточного `CloseHandle`; ошибки последующего cleanup не давали полного отчёта о владельцах. Handle — дескриптор ресурса операционной системы; после неясного результата закрытия его числовое значение само по себе не даёт права на повторную операцию. Реальные вызывающие участки также могут отбросить исходную ошибку Reader, поэтому хранить владельца только внутри возвращаемой ошибки недостаточно. Предпосылки и ограничения первоначального решения сохранены в [design review](reviews/design-review.md).

Изменение переиспользует существующий `serenaTreeHandle.closeOnce`. Исходный объект владельца хранит неизменяемый результат первой попытки. Два слота одного вызова принимают открытые владельцы до последующих metadata-проверок; завершение проходит через этот же механизм. Каждый неуспешно закрытый оригинал передаётся частному получателю процесса. Одинаковая Windows-ошибка у разных handles не объединяет их владельцев.

Публикация первого такого владельца под mutex одновременно закрывает допуск для последующих вызовов этих двух Readers. Уже допущенные вызовы продолжают владеть своим cleanup, даже если их native I/O началось позже публикации. Последующие вызовы не приобретают новые handles. Получатель сохраняется до завершения процесса; механизм автоматического повторного закрытия или сброса этого состояния не добавлен. Код: [получатель и завершение](../../../internal/api/state_read_beneath_root_custody_windows.go), [Windows Readers](../../../internal/api/state_read_beneath_root_windows.go).

При любой ошибке закрытия успешные байты очищаются и не возвращаются. Если одновременно была первичная ошибка чтения, её типизированные категория, операция и компонент сохраняются. Внутренняя составная причина оставляет диагностические `errors.Is`/`errors.As`, но не предоставляет общий `Unwrap` и не разрешает `errors.Is(err, os.ErrNotExist)`. Таким образом, смешанный результат «файл отсутствует, закрытие не подтверждено» не открывает ветвь создания compensation-файла. Обычная ошибка без cleanup failure сохраняется без замены. Код: [общие ошибки](../../../internal/api/state_read_beneath_root_common.go).

Production compensation по-прежнему напрямую вызывает `ReadClientConfigBackupBeneathRootNoFollow` с разрешённым пустым ожидаемым digest и прежний `Create`. Два частных function parameters позволяют адресно проверить развилку чтение → отсутствие → создание. Строгий backup adapter и его требование digest не ослаблены. Код: [compensation](../../../internal/api/managed_backend_install.go).

## 2. Точные исходники и история review

**Таблица 1. Входы исполнения.**

| Вход | Значение |
|---|---|
| Исходный commit #627 | `1edc1eed990990f73e6a3bc586f7e9449a4c5a13` |
| Исполненный original patch v2 | 36 035 байт; SHA-256 a358dbbed36fe836cfd0aa653f070242a830281d68c4e0de246ed7bb2dc15f5e. Публичный файл является явно связанной проекцией; его public hash отдельный. |
| Изменения | Три изменённых файла и два новых Windows-файла; точные preimage/postimage в [source-bindings.json](source-bindings.json) |
| Gofmt | PASS; байты пяти файлов не изменились |
| Зависимости владельца | Два существующих `serena_owned_tree` файла без изменений |
| Наблюдения перед командами | Пять postimage, два неизменённых helper, `go.exe`, `go.mod`, `go.sum`; это перечисленная область наблюдений, не доказательство всех транзитивных build inputs |

Первоначальный design review был **scoped PASS дизайна**, а фактический patch v1 получил **отказ до native-исполнения**. В v1 общий backup adapter нарушал пустой digest production compensation; тест с fake adapter этого не выявлял. Отдельно отсутствовало полное ожидаемое число попыток закрытия. Также исправлены явное присоединение concurrent-вызова до recovery и отсутствующие в pinned `x/sys` тестовые API-символы. [История отказа v1 и соответствие исправлениям v2](reviews/v1-rejection.md) сохраняет условия и последствия, а [проекция отвергнутого patch](inputs/candidate-v1-rejected.patch) — исторические изменения с исходными pins и объявленной заменой единственного path literal.

Повторный [actual-diff review v2](reviews/v2-diff-review.md) проверил код, исходные pins до чтения, итоговый frozen manifest и точное восстановление пяти postimage из patch. Его тогдашние `NOT_RUN` сохранены как исторические сведения. Затем исходный root-владелец выполнил настоящие форматирование и native-проверки; их результат приведён ниже. Этот внутренний review не заменяет последующее внешнее review актуального опубликованного commit.

Изолированная рабочая копия #627 создана из существующего object store. Первые две подготовительные кампании использовали store на A `004c54b8f564d9cd93a9662a1f8def4f56bbc3d5`; это не test source C. Исполнялись #627 и patch v2 из таблицы 1. Полный compensation-файл Source3ebe отличается: этот patch не объявлен допустимым whole-file overlay для исторического измерительного source.

## 3. Что действительно выполнено

**Таблица 2. Фактический разбор JSONL, отдельно для каждого режима.**

| Показатель | Обычный | `test_state_path_env` |
|---|---:|---:|
| JSONL events | 287 | 287 |
| Верхние тестовые корни | 14 | 14 |
| Подтесты | 38 | 38 |
| Test PASS events, корни + подтесты | 52 | 52 |
| Package PASS | 2 | 2 |
| FAIL / SKIP | 0 / 0 | 0 / 0 |
| Новые custody-корни / конечные сценарии | 7 / 20 | 7 / 20 |
| Защищённые исходные владельцы / подтверждённые отдельные recovery | 23 / 23 | 23 / 23 |

API даёт 12 корней и 38 подтестов, CLI — два адресных корня. Это выбранные Reader/compensation/CLI регрессии. Счётчик 52 включает PASS родительского теста и его подтестов; он не означает 52 независимых конечных сценария. Полные имена и машинный разбор — [trace-summary.json](trace-summary.json), публичные проекции JSONL — [обычный](traces/default.jsonl) и [tagged](traces/tagged.jsonl) JSONL.

**Таблица 3. Семь новых корней и наблюдаемые свойства.**

| Корень `TestStateReadCustody…` | Конечные сценарии | Проверенная область |
|---|---:|---|
| `NativeCloseOutcomes` | 12 | Успех, настоящий read error, checksum mismatch и отмена × неуспешное закрытие final, parent или обоих |
| `IntermediateFailure` | 2 | Ошибка промежуточного закрытия; отдельный результат каждого исходного владельца |
| `ClearsSuccessfulBytes` | 1 | Невозврат и очистка успешного буфера при неуспешном cleanup |
| `CompensationAbsenceGate` | 2 | Чистое отсутствие разрешает Create; отсутствие с неподтверждённым закрытием даёт ноль вызовов Create |
| `CompensationDefaultRoute` | 1 | Настоящий production wrapper: отсутствующий inverse создаётся, pending не переписывается, завершённый inverse читается без изменения bytes |
| `MixedDiagnostics` | 1 | Сохранение typed/native/cancel/deadline диагностик, nil cause, запрет mixed absence |
| `ConcurrentAdmission` | 1 | Уже допущенный вызов завершается; поздний допуск отклонён; явное bounded join до общей recovery |

Native-ошибка закрытия здесь настоящая: fixture устанавливает `PROTECT_FROM_CLOSE` на исходном handle до первой попытки. Все 23 оригинала в каждом режиме дали native error **6**, сохранили `Attempted=true`, `Closed=false` и оставались защищёнными после возврата Reader. Затем fixture под отдельным основанием снимала свою защиту и закрывала тот же оригинал. Проверяется неизменность первой ошибки и сохранение закрытого допуска после такой recovery. Это квалификация контролируемого отказа на защищённом оригинале, а не всех возможных причин отказа Windows `CloseHandle`.

В трёх read-error сочетаниях каждого режима второй настоящий read завершился native error **33** при запросах `[4096, 2]`; первичная операция осталась `read-final`. Это байтовая блокировка fixture, не подставленный статус чтения.

17 агрегированных fixture-строк каждого режима содержат **34 wrapper-mediated попытки** закрытия. Ещё одну попытку чистого отсутствия проверяет `requireAttempts(1)` в успешно выполненном точном source, без отдельной агрегированной строки. Поэтому **35 — source-asserted total, из них 34 trace-logged**. Счётчик наблюдает обёртку и сопоставлен с отсутствием обходных raw closes в Reader; независимого перехвата всех OS-вызовов не было. Настоящий default-route тест имеет дополнительный неинструментированный I/O и в эти 35 не включён.

## 4. Получение результатов и закрытие ресурсов

**Таблица 4. Исходные кампании; прежний FAIL сохранён.**

| Кампания | Команды | Процессный результат | SHA-256 исходной receipt |
|---|---:|---|---|
| [Source observation](execution/source_observation.json) | 5 | **FAIL_CLOSED**: первые четыре команды успешны; последняя `git cat-file` вернула 128, объект ещё отсутствовал в store | `4ae6d93bb79dcca0967dd10f57defffa5b349bc552a73c5203bef5ea18d9d357` |
| [Materialize](execution/materialize.json) | 7 | PASS_CLOSED после получения нужного объекта и создания отдельного worktree | `056ac188de7eb9646d00f2b261f3de4bfc2273c41ff945a4fef4427a5dc5722e` |
| [Apply](execution/apply.json) | 9 | PASS_CLOSED: preimage, patch check, apply, postimage, gofmt, diff/status | `36c45113f56a3b867b7244131cad8814a57792242893ae268bf214d3dfc5d1d4` |
| [Native](execution/native.json) | 5 | PASS_CLOSED: admission, два режима, status; исходный controller 196,1271083 с | `90a4d6eebf0f75211231362c2fe9707f1062234ade14580ee36c347c684bbd01` |

Независимый получатель прочитал и проверил **60 исходных файлов, 394 552 байта**: четыре config, четыре receipt и 52 stdout/stderr потока 26 команд. Размеры и SHA-256 совпали с native-привязками. Сохранены все 68 полных транспортных tool responses, включая восемь CONTROL-записей root/launch. Для последних подтверждена полнота разобранного содержимого; отдельная независимо закреплённая native-byte SHA для них не заявляется. Индекс и границы представления — [receiving.json](receiving.json).

Для всех 26 команд подтверждены завершение исходного процесса, нулевое число активных процессов Windows Job, закрытие native handles, сохранение и присоединение исходных stdout/stderr readers, EOF и закрытие pipe/capture. Потоки не усечены: `bytes_seen == bytes_stored`. Timeout и принудительное Job termination отсутствуют. Каждый исходный controller отдельно завершён, его captures закрыты. Неудачный source observation также полностью закрыт; последующий PASS не меняет его результата.

Текстовый транспорт допускает восстановление окончания строк только при уникальном совпадении native SHA-256 и размера. Для одной progress-строки Git worktree использован отдельный профиль: header LF, progress CR, terminal LF; 3 646 байт, SHA-256 `cde7190f9f0977afa7fd8f13c6cf83f825b95b4beb994fb594782834f133aec9`. Полный исходный tool response сохранён. Общий frozen receiver, проверки argv, исходных process owners и closure не изменялись.

Публичные JSON, captures и JSONL представлены с логическими ролями путей, включая ключи JSON и вложенные JSON/code strings. Полная карта original/public identities и объявленных преобразований находится в [projection-bindings.json](projection-bindings.json). Исходные native receipts/configs/52 streams и два historical patch сохранены отдельно с прежними SHA-256. Public hash не подменяет original hash. В JSONL изменяются только path literals полей Output; остальные поля, порядок, 287 events, результаты и native witnesses сохранены. Исторические patch-копии тоже являются literal-role projections и не называются byte-exact executed patch. Проецированные argv/config не исполнялись и требуют восстановления разрешённых ролей для намеренного повторения. Приватные transport objects и account/session identifiers не входят в репозиторий.

Сохранённые `inputs/candidate-v1-rejected.patch` и `inputs/candidate-v2-tested.patch` содержат буквальные context lines формата patch: начальный пробел, в том числе перед tab, является частью этого формата. Для этих двух точных путей в локальной `.gitattributes` задано `-whitespace`; `* -text` продолжает сохранять байты пакета. Это атрибуция синтаксиса evidence-файлов. Прежнее правило whitespace сохраняется без изменения; новые role projections и одна обычная comment-only строка source описаны отдельно, исходные исполненные bytes сохранены; `-diff`, глобальный `core.whitespace`, штатный push gate и scanner не меняются. Полный native `git diff --check` остаётся этапом root-публикации.


### 4.1. Фактический publication diagnostic и исправление представления

Native pre-push gate отклонил private commit 5348541df0ede09359eb7aae40efcc279d373cf8 (tree 4de3f6e5809e02bafb0ab695192a86443b663298, parent 1edc1eed990990f73e6a3bc586f7e9449a4c5a13) с PGG-SCAN-FINDING/range-coverage. Это отдельный отказ публикации; он не меняет результаты прежних Go runs.

Две последующие ordinary diagnostic campaigns фактически завершены: 5 и 6 исходных команд, 10 и 12 измеренных streams с CLOSED records. Exact range вернул exit 1 и 32 показанных machine-path findings; достигнут предел вывода, полный перечень причин не заявляется. Отдельные exact-path проверки дали machine-path/exit 1 для прежнего README:112, test source:43, historical v1 patch:234 и v2 patch:261. Scanner source pins совпали до/после. Полные original receipt bindings и безопасные diagnostic outputs — [publication-diagnostic.json](publication-diagnostic.json). Его campaign PASS означает завершение предусмотренной диагностики; scanner exit 1 сохранён как findings.

Исправление ограничено объявленными logical-path projections и одной обычной comment-only строкой в Windows test source. Четыре остальных source файла и все executable statements, build constraints и compiler directives сохранены. Историческая native-приёмка исполняла original candidate v2; новую source identity не выдаём за заново исполненную. Exact original/public hashes, comment bridge и границы находятся в [source-bindings.json](source-bindings.json). Данные B Source13 этим диагнозом не объясняются. Новый штатный gate, private amend, push и readback остаются следующими действиями root.

Первый launcher config для трёх comment diagnostics, по сообщению root, остановился на exact config SHA admission до создания runner из-за различия завершающего LF. Успешно исполнен отдельно привязанный config v2. Это не новый native test failure; сохранённый ранний отказ не переписывается.

## 5. Воспроизведение

Для проверки опубликованного пакета без запуска native-кода:

```text
python -I -S -B docs/qualification/go-reader-custody-20261130/verify-public-evidence.py
```

Проверка пересчитывает public file pins, связывает original capture hashes с original receipts, проверяет сохранённые closure fields и заново разбирает публичные JSONL. Для projections она проверяет явно записанные public identities и неизменные результаты; exact original-to-public derivation дополнительно подтверждён локально на retained originals. Без private role map публичный verifier не заявляет самостоятельного восстановления исходных префиксов. Это проверка сохранённых данных, не новый Windows-эксперимент.

Повторный native-run требует отдельной разрешённой Windows/amd64 тестовой области существующей среды. Использовать исходный commit из таблицы 1 и original patch v2, восстановленный по отдельным original pins из [его публичной проекции](inputs/candidate-v2-tested.patch), проверить все preimage/new-file absence и postimage, `gofmt -l` и `git diff --check`. Не применять отвергнутый v1. Для нового запуска выбрать новый принадлежащий тесту каталог под `@NATIVE_WORK_AREA@`; задать туда `TEMP`, `TMP`, `GOTMPDIR`, `MCPHUB_READER_CUSTODY_FIXTURES` и `MCPHUB_STATE_DIR_OVERRIDE`. Последняя переменная действует только в tagged-варианте; выбранные CLI-тесты также устанавливают изолированный test state root.

Использован существующий Go toolchain и уже доступный module cache, `GOENV=off`, `GOWORK=off`; наблюдённые toolchain hashes и argv с явно объявленными path roles находятся в [native execution](execution/native.json). В новом запуске зафиксировать своё разрешённое соответствие toolchain/cache, не приписывая ему старые hashes.

```powershell
$readerRun = '^(TestStateReadCustody|TestReadStateFileBeneathRootNoFollow|TestReadClientConfigBackupBeneathRootNoFollow|TestMCPFrontV3_ExactPinBindingKeepsLoaderChecksumOracle$|TestMCPFrontV3_RowsExclusivelyOwnSerenaPins$)'
go test -json -count=1 -p=1 -parallel=1 -timeout=120s -run $readerRun ./internal/api ./internal/cli
go test -tags=test_state_path_env -json -count=1 -p=1 -parallel=1 -timeout=120s -run $readerRun ./internal/api ./internal/cli
```

Сохранить отдельные stdout/stderr, exit codes и свидетельства завершения исходного процесса, Job, readers и controller. Принять 14 корней и 38 подтестов в каждом режиме с точными именами из `trace-summary.json`, без FAIL/SKIP; отдельно проверить 23 защищённых оригинала и 23 recovery, три настоящих read failures, отсутствие Create при mixed failure и неизменность source bytes. Fixture-каталоги не очищаются этим пакетом; их последующая уборка остаётся у владельца запуска по trash-first.

## 6. Границы результата

- Полные стандартный и tagged наборы API/CLI не выполнены этим запуском. Адресный concurrent-тест прошёл; race detector не запускался.
- Настоящий отказ metadata API и все прочие сочетания native metadata/cleanup остаются открытыми. Ошибки закрытия квалифицированы только для показанного защищённого оригинала.
- Это изменение существующего Go Reader, без Rust-адаптера, изменения Rust ABI или нового доказательства необходимости Rust. Исторические 21 Rust PASS и ограничение injected cleanup statuses сохраняются отдельно.
- Семь нулей старого v6, приёмник измерений, сопоставимый Go/Rust прогон, Unix/ARM64, установка Product и полный A–D остаток не закрываются этим результатом.
- Между исходными и историческими композициями нет объявленной whole-tree эквивалентности. Внешнее review опубликованного commit остаётся последующим этапом.

## 7. Карта свидетельств

**Таблица 5. Источники утверждений.**

| № | Источник | Что проверять |
|---|---|---|
| 1 | [source-bindings.json](source-bindings.json) | Base commit, пять точных изменений, helper pins, шаговые input maps, команды |
| 2 | [v1 rejection](reviews/v1-rejection.md), [v2 review](reviews/v2-diff-review.md) | Дефекты v1, исправления, независимые условия review и исторические `NOT_RUN` |
| 3 | [trace-summary.json](trace-summary.json), [default](traces/default.jsonl), [tagged](traces/tagged.jsonl) | Фактически выполненные тесты и native witnesses |
| 4 | [execution](execution/native.json), [captures.json](captures.json) | Исходные команды, closure fields, полный захваченный вывод |
| 5 | [receiving.json](receiving.json) | Exact-byte admission, отдельные CONTROL records и единственное mixed-EOL исключение |
| 6 | [artifact-index.json](artifact-index.json) | Размеры, SHA-256 и Git blob каждого файла пакета, кроме самого индекса |

Ни один pending review, новый commit, push или PR-body update не выдаётся здесь за выполненный: этот пакет фиксирует уже завершённую функциональную приёмку и точные входы для публикации в существующий #627.
