# Внутренний аудит native owner, границы Go/Rust и reader

> **Датированный снимок, сохранённый в `271347ed`.** Факты и исходные ограничения ниже сохранены; формулировки «следующий шаг» относятся к тому срезу. Оперативная очередь заменена [текущим разделом единого плана](../../../../.plans/2026-11/open-pr-integration-20261117.md) и [повторным аудитом](../plan-reaudit-20261201/README.md). Ремонт ссылок #623, публикация #660 R2 и Runtime13 metadata binding уже учтены там как выполненные в своих пределах. Этот отчёт не назначает их повторно.


Дата: 2026-12-01. Исполнитель: отдельный агент внутреннего аудита /root/native_audit. Назначение: фактическое основание для объединённого плана и существующего PR; это не внешнее человеческое ревью и не новый протокол native-квалификации.

**Вывод.** Текущие исправления RUST-01/RUST-02 в #631 уже имеют совместную квалификацию и отдельный полный успешный ordinary-прогон. Исправления GT1 и двух EOF-вызовов GT3 сохраняют принятый узкий статус. Их повторная квалификация не нужна только из-за старого handoff. Остаток C следует продолжать с уже подготовленной комбинации actual protected-close + malformed Release и сохранённого exact source/runtime profile. В POSIX reader обнаружено отдельное действующее условие блокировки: открытие конечного FIFO без писателя происходит до проверки типа объекта и не прерывается отменой context. Это подтверждено исходником и контрактом open; runtime reproduction **NOT_RUN**. Известный предел beginOwnedIO остаётся отдельным пунктом, а не новым обнаружением или опровержением квалифицированных EOF-вызовов.

## Оглавление

1. [Границы и происхождение доказательств](#1-границы-и-происхождение-доказательств)
2. [Зафиксированные версии и владельцы ответственности](#2-зафиксированные-версии-и-владельцы-ответственности)
3. [Действующие замечания](#3-действующие-замечания)
4. [Собственность и жизненный цикл native owner](#4-собственность-и-жизненный-цикл-native-owner)
5. [Актуальная квалификация C и остаток a217](#5-актуальная-квалификация-c-и-остаток-a217)
6. [Отмена, закрытие и коды завершения](#6-отмена-закрытие-и-коды-завершения)
7. [Reader: совместимость и реальные пределы квалификации](#7-reader-совместимость-и-реальные-пределы-квалификации)
8. [Минимальный оставшийся план](#8-минимальный-оставшийся-план)
9. [Необязательные упрощения](#9-необязательные-упрощения)
10. [Источники и термины](#10-источники-и-термины)

## 1. Границы и происхождение доказательств

Проверены текущие исходники ключевых production-путей создания, admission, наблюдения, остановки, завершения, выгрузки и передачи ошибок; соответствующие fault-тесты и опубликованные материалы квалификации; текущие Go Windows/POSIX reader и экспериментальный Rust reader. Это целевой аудит указанных контрактов, не утверждение о полном ревью каждого файла репозитория.

В ходе аудита не запускались сборки, тесты, модели, native fixtures, процессы на удалённом ПК или установки. Внешние PR и исходники не изменялись. Единственные записи — промежуточные копии прочитанных файлов и этот отчёт в локальной staging-области. Существующие активные workspaces и исходные результаты сохранены.

Прочитан канонический Orchestrarium AGENTS.shared.md и релевантные требования репозитория CLAUDE.md. AGENTS.md не найден в проверенных деревьях указанных PR. Применены architecture-review, go-concurrency-lifecycle и code-simplification: проверка владельца каждого ресурса, границ отмены и завершения, сохранения независимых ошибок и минимального изменения. Навыки не использованы как основание для лишних стадий или повторных запусков. [Источник 1](#источник-1)

**Таблица 1. Что означает доказательство в этом отчёте.**

| Уровень | Что установлено | Что из него не следует |
|---|---|---|
| SOURCE_CONFIRMED | Путь и условие следуют из точных опубликованных байтов и проверенного контракта системной операции | Что конкретный native-инцидент уже воспроизведён |
| STORED_TRACE_CHECKED | Независимо разобран сохранённый полный JSON, проверены размер, SHA-256, количества и завершённость событий | Что аудитор провёл новый тест или самостоятельно прочитал все частные native receipts |
| RECORDED_NATIVE_QUALIFICATION | Опубликованный отчёт/retained continuation описывает original native-процесс, результаты и закрытие; указана область | Что неизвестные комбинации, другие платформы или весь Product автоматически прошли |
| RUNTIME_NOT_RUN / UNKNOWN | Сценарий не выполнен данным аудитом или его точные оригиналы не получены | FAIL, глобальная невозможность восстановления или разрешение заменить оригиналы новым прогоном |

Свежий локальный continuation v34/v31 принят как текущая точка координации Root. Его границы соблюдены: headcfd45 принят; старые v6 originals не найдены только в перечисленных проверенных областях; подготовленные 14 файлов комбинированного сценария не пересоздаются; beginOwnedIO уже отмечен отдельно; A01/strict8 имеют собственную принятую область и не блокируются искусственно открытым остатком C.

## 2. Зафиксированные версии и владельцы ответственности

**Таблица 2. Точные reviewed heads.**

| PR | Head SHA | Ответственность |
|---|---|---|
| [#625](https://github.com/applicate2628/mcp-local-hub/pull/625) | a2dd0ee8ced2ab06a7940ad544cd48d8aa231e39 | Экспериментальный Rust native process owner, исходные Job/process/thread, suspended creation, admission, settlement |
| [#644](https://github.com/applicate2628/mcp-local-hub/pull/644) | f211482c735ffd1b37a733f57f809aff6fe6fce2 | Read-only ProcessView и identity/TokenUser; base #625 |
| [#631](https://github.com/applicate2628/mcp-local-hub/pull/631) | cfd43402251b5840a0271ac7b67fb2cc037b8972 | Граница Go/Rust, ABI, Go caller, отменяемое наблюдение, stdio, lifecycle/fault qualification; base #644 |
| [#627](https://github.com/applicate2628/mcp-local-hub/pull/627) | f8a40d56c22f2b864e19583b926a000e557d2c46 | Экспериментальный anchored Rust reader и актуальные изменения Go Windows reader/custody, их qualification |
| [#668](https://github.com/applicate2628/mcp-local-hub/pull/668) | 6e1652156130f77c4cda2b17dfa92209881064fd | Go reader close-error/absence behavior и POSIX-qualified consumer delta |

#631 новее 69113bed из старого handoff. RUST02 входит в 0f14e2d56064d90de1ac46ae60108935f72aa42f; RUST01 — в 775707b27925bb5c9909624c66de735498728ff1. Текущий cfd4340 добавляет материалы после квалификации, а не новое поведение этих исправлений. Проверенные native core-файлы #631 совпадают с #644; границу и native core не следует представлять как две независимо изменившиеся реализации. [Источник 3](#источник-3)

У #627/#668 ровно три пересекающихся изменённых пути: internal/api/managed_backend_install.go, internal/api/state_read_beneath_root_common.go, internal/api/state_read_beneath_root_windows.go. В #627 уже другая композиция cleanup error и retention исходных failed Windows owners. Перенос целого common/windows-файла из #668 поверх #627 потеряет новую семантику; POSIX и consumer delta #668 нужно переносить по смыслу с проверкой смешанного отсутствия/cleanup. Это текущая несовместимость композиции изменений, а не доказанный runtime regression объединённого source. [Источники 7–9](#источник-7)

#624/#626 относятся к измерениям и сравнительным материалам. Этот аудит не назначает их повтор и не выводит из измерений решение об adoption Rust. Source16 full ordinary/tagged FAIL остаются у действующего #627 owner; общий fixed-port fixture с #671 не доказывает текущий FAIL #671. Эти статусы не переносятся на другой head без соответствующего результата.

## 3. Действующие замечания

### 3.1. POSIX reader блокируется на FIFO до проверки типа

**Класс:** P2, функциональная ошибка в существующем пути; SOURCE_CONFIRMED; runtime **NOT_RUN**.

**Владелец:** действующий POSIX/Go reader owner #668 с координацией #627 при композиции.

**Происхождение:** условие существовало в базовом/#627 POSIX reader; #668 не вводит его своим close-error delta.

**Точное место:** [state_read_beneath_root_posix.go:110–140 на 6e1652](https://github.com/applicate2628/mcp-local-hub/blob/6e1652156130f77c4cda2b17dfa92209881064fd/internal/api/state_read_beneath_root_posix.go#L110-L140). На строке 119 конечный компонент открывается через unix.Openat с O_RDONLY | O_NOFOLLOW | O_CLOEXEC. Проверка S_IFREG выполняется лишь на строках 126–132; следующая проверка ctx.Err() — на строке 140.

**Условие:** конечный компонент в разрешённом rooted path — FIFO (именованный канал) без процесса, открывшего его для записи. Для read-only open без O_NONBLOCK стандартный контракт ожидает писателя. O_NOFOLLOW запрещает следование по символической ссылке, но не превращает FIFO в обычный файл и не отменяет ожидание. [Источник 10](#источник-10)

**Причинная цепочка и последствие:** Openat блокируется → Fstat и отказ по типу недостижимы → отмена context не обрабатывается → функция не возвращает ожидаемую ошибку unsafe-object/canceled, а исходный parent descriptor остаётся удержанным до выхода из заблокированного вызова. Это отказ в завершении reader-вызова при конкретном допустимом для файловой системы объекте. Здесь не утверждается чтение данных вне root, утечка после возвращения функции или уже наблюдённый инцидент Product.

Текущая POSIXSecurityMatrix проверяет directory-as-final и отмену до операции/между чтениями обычного файла. Эти случаи не закрывают FIFO-open: [state_read_beneath_root_posix_test.go:76–112](https://github.com/applicate2628/mcp-local-hub/blob/6e1652156130f77c4cda2b17dfa92209881064fd/internal/api/state_read_beneath_root_posix_test.go#L76-L112).

**Минимальное направление исправления:** сделать acquisition конечного объекта неблокирующим для FIFO, затем проверить тип на том же полученном descriptor и отказать не-regular объекту; сохранить no-follow chain, текущие close/error правила и отсутствие повторного открытия пути. O_NONBLOCK — конкретный кандидат для этого условия, но не обещание абсолютной отменяемости всех файловых систем и device operations. Возврат из вспомогательной goroutine по context при оставшемся живом Openat не исправляет владение.

**Оставшаяся целевая проверка после исправления:** только собственный FIFO без писателя, тот же original-process backstop; ожидаются своевременный отказ, nil bytes, закрытие приобретённых descriptors, отсутствие постороннего writer/reopen; отдельно schedule отмены около final acquisition и неизменность обычного regular-file/cap/checksum результата. Новый fixture в этом аудите не создан.

Замечание блокирует утверждение о полноте POSIX nonregular-object rejection/отмены, но не отменяет ранее принятые ограниченные POSIX consumer-тесты, C zero-presence qualification или A01/strict8.

### 3.2. beginOwnedIO: известный остаток ограниченности тестового ожидания

**Класс:** подтверждённый предел failure-path test harness; текущий отдельный residual, **не новое обнаружение**.

**Владелец:** #631 Go lifecycle tests.

**Runtime данного аудита:** NOT_RUN.

**Точное место:** [io_lifecycle_windows_test.go:29–54 на cfd4340](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/go/io_lifecycle_windows_test.go#L29-L54).

В cleanup на строке 35 file.Close вызывается синхронно до запуска select с трёхсекундным таймером. Если Close не возвращается, этот таймер не ограничивает cleanup. В await на строках 49–53 выбирается результат или таймер без последующей проверки исходного абсолютного deadline. Если оба готовы к моменту возобновления goroutine, выбор результата не доказывает получение до deadline.

Это касается вспомогательного beginOwnedIO пяти соседних IO lifecycle roots. Не следует переносить проблему обратно на два EOF callers: они уже используют другой, исправленный pipeEOFReader с одним исходным reader, одним close attempt, абсолютными work/cleanup deadlines и сохранением timeout-классификации при позднем получении результата. [Источник 5](#источник-5)

**Минимальная оставшаяся работа, если owner закрывает этот residual:** использовать ту же модель исходных операций и deadlines, адаптировав результат к ioOutcome; проверить held-close, held-reader и simultaneous-ready schedules. Один ordinary PASS не доказывает эти отрицательные schedules. Исправление не требует production pipe/pump abstraction, нового registry или замены caller-owned endpoints.

## 4. Собственность и жизненный цикл native owner

**Таблица 3. Владелец ресурса и граница завершения.**

| Ресурс/состояние | Единственный ответственный путь | Установленная граница |
|---|---|---|
| Исходные Job, process, primary thread | Rust NativeOwner | At-create Job membership и suspended CreateProcessW; owner сохраняется после успешного создания даже при ошибке чтения creation time |
| Admission | NativeOwner.admit_and_resume | Однократная попытка; policy использует наблюдение исходного process handle, не поиск нового PID |
| Read-only identity view | ProcessView / TokenUser | Borrowed original handle; самостоятельного lifecycle owner не создаёт |
| Go Owner и native allocation | Owner.raw, сериализация Owner.mu | Ненулевой owner возвращается и учитывается независимо от валидности outcome metadata |
| Загруженная DLL | Library.raw, Library.live, Library.mu | Выгрузка запрещена, пока существуют native owners; failed unload сохраняет carrier |
| Временные stdio duplicates | duplicateStdio / owned copies | Оригиналы caller остаются у caller; копии удержаны через RawConn.Control и закрываются отдельным путём |
| Отменяемый observer | FinishContext | Отменяет только это наблюдение; не вызывает Stop/Release, не закрывает streams |
| Terminal native cleanup | NativeOwner.finish | Сначала root exit + Job active=0, затем по одной close attempt; Complete и CleanupFailed — разные результаты |
| Allocation release | Rust release + Go Owner.Release | Освобождает terminal allocation; не является остановкой, ожиданием или повторной попыткой закрыть OS handles |

At-create binding находится в [windows.rs:355–475](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/src/windows.rs#L355-L475): Job имеет kill-on-close; PROC_THREAD_ATTRIBUTE_JOB_LIST передаётся в CreateProcessW, а original handles входят в возвращённый owner. Ошибка GetProcessTimes после создания сохраняется как observation failure внутри owner. Этот путь не превращает успешное создание процесса в ошибку без владельца.

[finish:620–679](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/src/windows.rs#L620-L679) кеширует terminal result. Каждый original slot потребляется однократно. На CloseHandle failure сохраняется факт неудачи и raw code; автоматического повтора по числовому handle нет. **CleanupFailed означает неуспешную попытку закрытия, а не доказанное закрытие.** Нельзя переименовать такое состояние в Complete после того, как тест отдельно восстановил известные ему protected handles. Drop выполняет fallback kill-on-close, но не утверждает settlement.

На Go-границе [New:359–369](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/go/bridge_windows.go#L359-L369) сохраняет ptr при malformed metadata. [Release:413–431](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/go/bridge_windows.go#L413-L431) учитывает фактическое обнуление pointer независимо от ошибки декодирования outcome. Поэтому подготовленная комбинация real cleanup failure + malformed Release проверяет реальную границу независимых фактов: ошибка сообщения не должна возродить уже освобождённый owner или испортить live count.

Числовая проверка структуры ABI не превращает произвольные pointer значения в безопасные. Здесь DLL — доверенный загруженный компонент с договором о валидности памяти; этот эксперимент не является sandbox для враждебной DLL. Это ограничение архитектуры, не новый дефект текущего принятого scope.

## 5. Актуальная квалификация C и остаток a217

### 5.1. Два zero-presence исправления уже квалифицированы

**Таблица 4. Исправление и точный контракт.**

| Пункт | Текущее изменение | Что сохранено |
|---|---|---|
| RUST-02 | Status/native-failure и cleanup mask несут наличие ошибки отдельно от raw numeric code; ноль остаётся ошибкой при установленном status/bit | Базовый version-1 outcome 48 bytes, lifecycle и raw code |
| RUST-01 | Version-2 identity report 28 bytes содержит отдельный token_close_failed; Go использует соответствующий optional export | Legacy v1 report 24 bytes и callback v1 layout 120 bytes остаются; отсутствующая v2 capability не выдаётся за lossless v1 fallback |

RUST02-only intermediate commit не проходил отдельной native qualification. Принят combined final source с обоими исправлениями на 775707b. Synthetic raw-zero cases проверяют представление наличия ошибки, а не естественное возникновение нулевого кода после неуспешной операции Windows. [Источник 3](#источник-3)

**Таблица 5. Сохранённые результаты, которые нельзя слить в один PASS.**

| Набор | Статус и счёт | Ограничение |
|---|---|---|
| Rust build/unit qualification | 4 builds; 23 FFI unit tests PASS, 0 FAIL/ignored | Combined current source; synthetic fault scope |
| Первый ordinary Go package | 55 roots / 82 subtests PASS; 2 roots / 4 subtests FAIL; package exit 1 | Не был задан owned identity-fixture input; исходный FAIL остаётся |
| Targeted fixture continuation | 2 roots / 4 subtests PASS | Сам по себе не полный повтор package |
| Отдельный полный ordinary Go -race successor на 775707b | 57 roots / 86 subtests PASS; package exit 0; 0 FAIL/SKIP | Это отдельный исходный запуск с правильным fixture |
| Legacy identity v1 caller / новая DLL | 8 roots / 9 subtests PASS | Совместимость старого layout, не lossless zero-presence v1 |
| Controlled qualification driver | 60 selected / 62 deeper cases PASS | Не следует прибавлять к числу ordinary roots |
| Старый decoder как negative control | Ожидаемый command exit 1; 2 selected / 4 deeper cases FAIL | Успех проверки отрицательного контроля не превращает исполняемый тест в exit 0 |

Независимо проверен полный сохранённый ordinary JSONL: **128892 bytes**, SHA-256 **470c34021581c05a9598903482ffb7be8bfd7b3283d89e2a40ef576d787bec42**, 576 events. Каждое из 57 root names и 86 subtest names имеет ровно один run и один pass; FAIL/SKIP нет; package PASS один. Это самостоятельная проверка содержимого уже опубликованной трассы, без нового runtime-запуска. [Источник 4](#источник-4)

Оригинальный build-binder FAIL также остаётся: первоначально искали artifact в release/deps, затем связали реально полученный Cargo output из release/build/.../out без повторения успешной сборки ради нового имени. Новый полный ordinary successor повторно использовал qualified DLL/child/runner; его summary фиксирует шесть commands, двенадцать readers и закрытие всех исходных операций. Сами частные native receipts не были заново транспортированы данным аудитором.

Переход qualified source к publication включает единственную из 45 selected source files текстовую правку FFI README: две machine-specific historical command paths заменены на caller-selected LabRoot; размер 56294 → 56277 bytes. Остальные 44 source files сохраняются. Current cfd4340 evidence отдельно фиксирует full ordinary successor. Root уже независимо принял actual head и все 45 selected source bytes в headcfd45; никакой новый повтор только для этого отчёта не требуется.

По актуальному continuation v34/v31 retained Root receipt v2: **2327 bytes**, SHA-256 **492854cfaa2762276f0b0bf7e35b3b4e7b908eead0a18ed5bf3c3771906b6e12**. Это локально принятый receipt из текущего continuation; предыдущая transport-normalized запись сохранена как superseded, а не переписана под новое доказательство.

### 5.2. Остаток a217 нужно адресовать по конкретным текущим путям

**Таблица 6. Disposition старых замечаний.**

| Замечание | Текущий статус | Что ещё нельзя заявлять |
|---|---|---|
| RUST-01 | Исправлено и совместно квалифицировано, таблицы 4–5 | Что legacy v1 стал lossless для zero presence |
| RUST-02 | Исправлено и совместно квалифицировано, таблицы 4–5 | Что синтетический zero code — естественно воспроизведённая OS failure |
| A217-GO-01, loader rejection + failed unload | Current Open сохраняет non-nil partial Library с error; конструкторы запрещены до ready; явный Close сохраняет carrier при failure | Естественная native FreeLibrary failure не квалифицирована |
| GT1, ordinary owner cleanup скрывал CleanupFailed | Исправлен: ordinary own сообщает test error; current bytes совпадают с accepted fix; отдельные explicit-fault callers освобождают owner своим путём | Что ранее скрытый FAIL задним числом стал PASS |
| GT3, два EOF callers | Исправлены и квалифицированы: исходный reader, один Close, absolute deadlines, timeout не стирается late receive | beginOwnedIO и повторный await не входят автоматически в этот договор |
| GT2, natural unload failure | UNKNOWN/open вне controlled return-value fixture | Контролируемый FALSE при сохранённом LoadLibrary ref не равен реальному отказу Windows FreeLibrary |
| Metadata + actual cleanup failure | Отдельная подготовленная комбинация ещё ждёт runtime profile | Однофакторные тесты не закрывают её по композиции |

В #631 [Open/Close:192–234](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/go/bridge_windows.go#L192-L234) ошибка выгрузки определяется BOOL возвратом, а не ненулевым raw code. Частичный Library сохраняется; только Close разрешён до полноценной готовности. Native resource не считается потерянным лишь потому, что Open вернул error.

GT3 evidence сохраняет исходные два FAIL/exit 1, промежуточные 31/64 ложных late accepts и final 0/64. Отрицательный контроль должен оставаться отрицательным; итоговый receiving PASS относится к обнаружению/закрытию контролируемой ошибки. [Источник 5](#источник-5)

Полный a217 review относился также к private composition с wait/members файлами. Не все его пути существуют в текущем public #631. Поэтому нельзя объявить все a217 замечания закрытыми одной ссылкой на публичный head или автоматически перенести неопубликованные возможности в Product. [Источник 6](#источник-6)

## 6. Отмена, закрытие и коды завершения

[FinishContext:11–78](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/go/finish_context_windows.go#L11-L78) не создаёт goroutine для abandoned native wait. Он использует TryLock, существующий Finish(0) и один переиспользуемый timer; context отменяет observer. Native terminal/error, фактически наблюдённый probe, имеет приоритет перед concurrent cancellation. Уже начатый native call невозможно прервать этим context, и hard real-time bound не заявляется. Ошибка context и cause сохраняются; это отдельный договор от reader ctx.Err().

Для старого consumer-v6 точная сравнительная семантика оформлена в stop-contract.md. Источник этого договора — frozen consumer source 3ebe335a2f666a5279d7fafc31a6f4dc3feedff4 и overlay **11107 bytes**, SHA-256 **c7218f274e9ef00906eff79975ca439f48974ef0fd9593f7198fc27a65a7b6c8**. Это не автоматическая квалификация текущего #631 для Product. [Источник 11](#источник-11)

**Таблица 7. Не смешивать три независимых результата.**

| Сценарий consumer-v6 | Primary result | Raw child exit | Closure evidence |
|---|---|---|---|
| Healthy после pre-canceled observers, затем explicit stop | nil | Сохранён фактически полученный код; исторически Go 1, Rust 0 | Нужны исходные lifecycle objects и исходный stop deadline |
| Final reply, natural exit | nil | Требуется 0 | Нужен natural-drain settlement, не только ответ RPC |
| Lifetime context cancel | errors.Is(context.Canceled) | Исторически Go 1, Rust 0; это не следует нормализовать в 0 | Нужны исходные owner/readers/lifetime joins и file-close evidence |

Raw exit code, primary cancellation и подтверждённое закрытие — разные поля. Совместимость — это сохранение выбранного договора и всех raw фактов. Требование одинакового внешнего CLI exit, если оно появится, должно иметь отдельную явную спецификацию.

В прежнем proof Go имеет members_exited=true и accounting_known=true, но original_job_exited=false. Rust имеет original_job_exited=true, но members_exited=false и accounting_known=false. Валидный договор использует **original_job_exited OR (members_exited AND accounting_known)**. Значение active=0 при accounting_known=false не превращается в известный учёт. Нельзя переписать false/unknown поля ради симметричной таблицы.

Closure включает original root wait и owner identity; исходный ненулевой deadline; восемь completion signals — root, stdout, stderr, watcher, lifetime, stop, input и ChildExited; шесть file-close records без ошибки и с подтверждённой недействительностью descriptors; native settlement и повторное наблюдение того же terminal объекта. Десятисекундное observer-ожидание не заменяет исходный stop deadline 2 s или natural-drain deadline 5 s. [Источник 11](#источник-11)

### Старые v6 originals и новые clock runs

Old v6 обозначает четыре Go–Rust–Rust–Go arms, двенадцать cases и 264 RPC. Старый DLL hash начинается dfa87a10; он не равен current qualified DLL. Семь старых нулевых RPC значений не доказывают zero latency, speedup или универсальную clock quantum.

Новая серия 29 ноября тоже имеет четыре arms / двенадцать cases / 264 RPC и восемь новых нулевых Go RPC blocks. Для неё равенство Go-origin timestamps и положительный охватывающий QPC interval при frequency 10,000,000 Hz описывают новый наблюдённый эффект. Они не объясняют по отдельности семь старых нулей и не восстанавливают старые originals. [Источник 12](#источник-12)

Первый PowerShell prepare exit 1 и первый MSVC build exit 0 с unsettled Job cleanup/forced termination остаются историческими FAIL/CLOSED. Сборка с последующим принудительным завершением не становится accepted artifact из-за exit 0 компилятора. Позднейший LLD artifact имеет отдельное происхождение. Возможные mspdbsrv/vctip — гипотеза, не установленная причина старого failure.

Текущий точный статус: old-v6 originals не найдены в проверенных retained scopes; глобальное отсутствие и невозможность восстановления не установлены. Новый запуск не может быть заменой точного старого source/output/receipt.

## 7. Reader: совместимость и реальные пределы квалификации

### 7.1. Go Windows custody

В #627 [state_read_beneath_root_custody_windows.go:7–76](https://github.com/applicate2628/mcp-local-hub/blob/f8a40d56c22f2b864e19583b926a000e557d2c46/internal/api/state_read_beneath_root_custody_windows.go#L7-L76) failed original owner сохраняется process-scoped независимо от того, сохранит ли stateless caller returned error. Повторной CloseHandle попытки нет. Публикация failed owner закрывает admission новых reader calls; уже admitted вызовы продолжают собственный cleanup. Это не обещание остановить уже начатый native I/O.

У вызова два slots; следующий приобретённый handle записывается до metadata/закрытия предыдущего. Смешанная primary/cleanup ошибка возвращает nil bytes и сохраняет диагностику; custom Is/As сознательно не выдаёт os.ErrNotExist как разрешение компенсирующего создания, когда cleanup не подтверждён. Этот контракт содержится в [common.go:70–123](https://github.com/applicate2628/mcp-local-hub/blob/f8a40d56c22f2b864e19583b926a000e557d2c46/internal/api/state_read_beneath_root_common.go#L70-L123).

Опубликованный qualification source — #627 base 1edc1eed990990f73e6a3bc586f7e9449a4c5a13 плюс five-file patch v2, **36035 bytes**, SHA-256 **a358dbbed36fe836cfd0aa653f070242a830281d68c4e0de246ed7bb2dc15f5e**. Текущая publication проекция v2 содержит оговорённые comment-only изменения; это не новый прогон. [Источник 7](#источник-7)

В каждом ordinary/tagged режиме принято 14 roots / 38 subtests, включая семь новых custody roots / двадцать terminals. В каждом режиме реально получены **23 protected-original CloseHandle failures** и отдельно выполнены 23 recovery действия; native error 6, Attempted=true, Closed=false сохранялись после reader. Три actual ReadFile lock violations с кодом 33 зафиксированы при requested sizes [4096, 2]. Recovery fixture не исправляет историческую запись first-close failure.

Независимо разобраны public path-projected traces: default 74974 bytes, SHA-256 b7cb135fbe9b4f6192f866c1ac8af3078e5dda8c44b9252b83fb96b881dcbbb7; tagged 74931 bytes, SHA-256 a0885e17e0bb0ff5b761fce00256f7528777229787a1a8b89395c8f84fe30fd1. Каждая содержит 287 events, 14 roots / 38 subtests с одним run/pass, два package PASS, без FAIL/SKIP. Это проверка опубликованных проекций, не утверждение, что они byte-for-byte равны private native streams.

Race detector в этой qualification не выполнялся. Не закрыты все native metadata + cleanup комбинации, Rust adapter, ARM64/Unix или полный Product/API/CLI. Source16 full FAIL не исчезает из-за этих выбранных PASS.

### 7.2. Rust anchored reader

Rust reader следует retained-parent no-reparse chain, читает и хеширует через тот же final handle и ограничивает объём remaining+sentinel. Это не atomic snapshot содержимого при concurrent writes и не доказательство авторизации данных по одному SHA-256.

В [windows.rs:382–399](https://github.com/applicate2628/mcp-local-hub/blob/f8a40d56c22f2b864e19583b926a000e557d2c46/experiments/rust-anchored-read/src/windows.rs#L382-L399) CloseHandle выполняется ровно один раз, но failed original owner потребляется; ReadError сохраняет code, а не process custody carrier как в новом Go Windows reader. Это объявленное ограничение экспериментального контракта. При замене текущего Go поведения требуется сохранить custody/admission, а не только перевести enum ошибки.

Новый reader read-cleanup отчёт содержит 21 passed test. Actual ReadFile error 33 действительно induced через byte lock; close statuses в этом наборе **подменяются после успешного настоящего close**. Ранее metadata/close matrix также использовала injected outcomes после успешных OS operations. Эти доказательства не равны actual native metadata/CloseHandle failures. Нельзя переносить 23 реальные Go close failures на Rust reader. [Источник 8](#источник-8)

**Таблица 8. Контракты, которые adapter должен явно согласовать до adoption.**

| Свойство | Экспериментальный Rust reader | Текущий Go reader |
|---|---|---|
| Data cap | Положительный caller cap, максимум 1 MiB | State: 1 MiB; client-config backup: 16 MiB |
| Digest | Обязательные 32 bytes SHA-256 | State: обязательный hex digest; fresh backup capture допускает пустой, persisted pin — нет |
| Отмена | AtomicBool → Canceled category | context.Context, сохранение ctx.Err(); context.Canceled и DeadlineExceeded различимы; отдельный context.Cause не извлекается |
| Root path | Обычный drive-absolute Windows root; UNC/device/verbatim отвергнуты | Windows cleaning/UNC translation; POSIX отдельная реализация |
| Ошибки и отсутствие | Rust category/native code, без готового Go absence projection | Category/operation/component + typed absence; mixed cleanup не разрешает компенсацию |
| Failed-close custody | Code retained, original owned slot consumed | Новый Go Windows process custody и fail-closed admission |
| Платформы/граница | Non-Windows unsupported; Go FFI adapter отсутствует | Go Windows/POSIX callers уже существуют |

Размеры MiB здесь двоичные: 1 MiB = 1,048,576 bytes. Совместимость в таблице 8 — действующий owner scope, не список причин переписать текущий Product в Rust.

### 7.3. POSIX qualification #668

Уже принят прежний POSIX scope 5 roots / 15 subtests per mode на 1b7655ae9a0dec7d6821d8419087fd92ccadbb62 и отдельный Source52 consumer scope 3 roots / 7 subtests per mode на 52a2d9ef57b7c372b9fa149adf062ad7e503b22d. Последний выполнен на существующем Linux/amd64 окружении; source map проверял 3867 paths, а дополнительный managed_backend_install delta был рассмотрен в выбранных функциях, не как тождество всего файла. [Источник 9](#источник-9)

Эти PASS относятся к reject-incomplete-absence, retention read-close failure и backup no-follow policy. Они не квалифицируют interrupted Windows→WSL timeout/HOLD ownership и не проверяют условие FIFO из §3.1. Удаление/переименование pathname на POSIX само по себе не доказывает закрытие уже открытого descriptor.

## 8. Минимальный оставшийся план

**Таблица 9. Действия в существующих зонах ответственности.**

| Порядок/owner | Конкретное действие | Критерий остановки |
|---|---|---|
| C / #631, ближайшее | Довести exact runtime profile для уже сохранённого набора 14 files / 145157 bytes; использовать существующий E vendor после typed ENOENT старого D route; исходный fixture не менять | Exact reviewed source/runtime/vendor content binding принят до единственного адресного original run |
| C / #631, тот же набор | Выполнить подготовленный один Go root / два subcases: actual protected-close mask 7 + controlled Release out.size=47 | Сохранены независимые OS cleanup failure, malformed metadata, pointer clearing/live count, отсутствие повторного close; original process/readers/fixtures закрыты либо FAIL/UNKNOWN сохранён |
| C historical evidence | Продолжить только адресное получение exact old-v6 originals в ещё не проверенных известных retained scopes | Exact bytes/source/output/receipt восстановлены либо ограниченная запись UNKNOWN с перечисленными scopes; новый замещающий прогон не нужен |
| C lifecycle / GT3 residual | Отдельно решить beginOwnedIO §3.2 в существующем owner | Held-close/held-reader/deadline controls проверены; не переписывать уже принятые два EOF callers без причины |
| C / GT2 | Сохранять natural FreeLibrary failure UNKNOWN, пока нет безопасного исходного сценария реального отказа | Controlled fixture не повышается до native-natural PASS; отсутствие сценария не порождает бесконечные прогоны |
| Reader #668 + #627 | Зафиксировать POSIX FIFO §3.1 как действующий source-confirmed defect, runtime NOT_RUN; минимальная правка и адресная проверка в owner | FIFO timely refusal и original resources closure доказаны; affected normal reader behavior сохранено |
| Reader composition | Согласовать три пересекающихся пути с latest Go Windows custody и POSIX consumer semantics | Нет whole-file downgrade; mixed absence/cleanup остаётся fail-closed; требуемые affected gates выполнены на итоговом source |
| Reader Rust adoption | До подстановки согласовать таблицу 8 и недостающие actual native failure комбинации | Product contract и custody сохранены; экспериментальный PASS не становится adoption decision автоматически |

Для первой строки current continuation уже определяет подход: собственный Cargo config, существующий vendor, offline/locked, полная привязка vendor content, отдельный собственный target. Этот аудит не предлагает новую постоянную среду, новую загрузку зависимостей или новый fixture.

Новые source changes должны получать только проверки изменённого риска плюс обязательные repository gates на этапе действительной публикации/интеграции. Перезапуск current full ordinary, всех 45 source checks, accepted Go custody или A01/strict8 лишь для одинаковых цифр в новой сводке не добавляет основания и не требуется.

Полный C и полный A–D остаются не принятыми целиком. Это не уменьшает отдельно принятые C zero-presence/headcfd45, A01/strict8 и reader scopes. Отчёт не меняет owner результата Source16, не объявляет #671 сломанным по общему fixture и не создаёт ещё один пересекающийся PR.

## 9. Необязательные упрощения

1. Если owner исправляет beginOwnedIO, переиспользовать уже понятную модель исходного reader/close/deadlines из pipeEOFReader. Выделять общую деталь только если это уменьшит дублирование без стирания ioOutcome и тестовых границ. Отдельная production-библиотека для этого не нужна.
2. Сохранять один outcome decoder и общий путь Finish(0)/Finish(milliseconds). Не создавать вторую схему состояния для context observer: текущая реализация уже отделяет отмену ожидания от lifecycle.
3. При композиции reader оставить единую типизированную политику отсутствия и cleanup. Не наращивать параллельные errors.Join wrappers, если они снова откроют errors.Is(os.ErrNotExist) при незавершённом cleanup.
4. Qualification summaries полезно держать компактными и ссылаться на точные raw/projection artifacts. Нельзя сократить историю удалением первых FAIL или объединением controlled-negative exit 1 с ordinary PASS.

Эти предложения не блокируют принятые результаты. Они не означают необходимости рефакторинга перед адресной проверкой C.

## 10. Источники и термины

### Источник 1

Каноническое руководство [Orchestrarium shared/AGENTS.shared.md](https://github.com/applicate2628/Orchestrarium/blob/main/shared/AGENTS.shared.md); repository [CLAUDE.md на cfd4340](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/CLAUDE.md). Прочитаны в рамках аудита; руководство не заменяет собственную проверку конкретного source.

### Источник 2

Точные PR/head и source links даны в таблице 2 и у соответствующих замечаний. Локальный текущий coordinator input: latest_continuations_reads.json, v34/v31, полученный Root; этот файл не является публичным native receipt.

### Источник 3

[#631 zero-presence qualification README](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/verification/zero-presence-qualification-20261201/README.md) и [source-and-qualification.json](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/verification/zero-presence-qualification-20261201/source-and-qualification.json).

### Источник 4

[Полный ordinary JSONL](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/verification/zero-presence-qualification-20261201/ordinary-full-20261201.jsonl) и [receiving summary](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/verification/zero-presence-qualification-20261201/ordinary-full-20261201.json).

### Источник 5

[EOF watchdog qualification](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/verification/eof-watchdog-20261130/README.md) и [current pipeEOFReader](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/go/stdio_windows_test.go#L162-L260).

### Источник 6

[a217 review index](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/verification/stdio-consumer-2026-11-26/continuation-363b/full-a217-review/README.md). Содержит старый review scope; текущая применимость проверялась по конкретным файлам.

### Источник 7

[Go reader custody qualification](https://github.com/applicate2628/mcp-local-hub/blob/f8a40d56c22f2b864e19583b926a000e557d2c46/docs/qualification/go-reader-custody-20261130/README.md) и current Go source links в §7.1.

### Источник 8

[Rust reader API/limits](https://github.com/applicate2628/mcp-local-hub/blob/f8a40d56c22f2b864e19583b926a000e557d2c46/experiments/rust-anchored-read/README.md), [read-cleanup qualification](https://github.com/applicate2628/mcp-local-hub/blob/f8a40d56c22f2b864e19583b926a000e557d2c46/docs/modernization/verification/reader-read-cleanup-20261126/README.md), [earlier failure matrix](https://github.com/applicate2628/mcp-local-hub/blob/f8a40d56c22f2b864e19583b926a000e557d2c46/docs/modernization/verification/reader-failure-matrix-2026-11-25/README.md).

### Источник 9

[Текущий #668 PR с Source52 evidence](https://github.com/applicate2628/mcp-local-hub/pull/668) и [Go reader close-error qualification](https://github.com/applicate2628/mcp-local-hub/blob/6e1652156130f77c4cda2b17dfa92209881064fd/docs/modernization/verification/go-reader-close-errors-20261122/README.md). Статусы из PR body динамические; code references в §3.1 закреплены SHA.

### Источник 10

[POSIX open(3p), раздел O_NONBLOCK](https://man7.org/linux/man-pages/man3/open.3p.html), [Linux fifo(7)](https://man7.org/linux/man-pages/man7/fifo.7.html), [Linux open(2)](https://man7.org/linux/man-pages/man2/open.2.html). Подтверждают блокирование read-only FIFO open без писателя и смысл неблокирующего открытия; не доказывают bounded latency произвольного device/filesystem. Это контрактная опора вывода §3.1, а не runtime evidence проекта.

### Источник 11

[Current explicit stop contract for original consumer-v6](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/verification/zero-presence-qualification-20261201/stop-contract.md) и [исторический consumer-v6 report](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/verification/stdio-consumer-2026-11-26/continuation-363b/consumer-v6/README.md).

### Источник 12

[Новая clock series 2026-11-29](https://github.com/applicate2628/mcp-local-hub/blob/cfd43402251b5840a0271ac7b67fb2cc037b8972/experiments/rust-process-owner/ffi/verification/stdio-consumer-2026-11-26/continuation-363b/clock-run-20261129/README.md).

**Термины.** ABI — двоичный интерфейс вызовов/структур между компонентами; FFI — граница вызова другого языка; DLL — динамически загружаемая библиотека Windows; Job — объект Windows для принадлежащей ему группы процессов; owner — объект, ответственный за исходный ресурс и его lifecycle; custody — удержание исходного failed owner независимо от discarded error; settlement — подтверждённый terminal результат наблюдения/cleanup; EOF — конец потока; FIFO — именованный канал; RPC — удалённый вызов по транспортному каналу; QPC — QueryPerformanceCounter, счётчик для измерения времени. PASS/FAIL/UNKNOWN всегда относятся к указанному source, сценарию и уровню доказательства.
