# POSIX FIFO reader — адресная квалификация 1 декабря 2026

## Содержание

- [Источник и исправление](#источник-и-исправление)
- [Реальное выполнение](#реальное-выполнение)
- [Приёмка исходных владельцев и свидетельств](#приёмка-исходных-владельцев-и-свидетельств)
- [Границы результата](#границы-результата)

## Источник и исправление

Проверен точный head PR №668 `6e1652156130f77c4cda2b17dfa92209881064fd` с изменениями двух файлов ниже. Patch до добавления этого отчёта: 5963 байта, SHA-256 `c252f4e6fcbcfbb4fffb20e21fb2857bef7b113d023597d628bcfb9c573a51b6`.

Final-component `Openat` приобретает дескриптор с `O_NONBLOCK`, чтобы FIFO без писателя достиг проверки типа. После `Fstat`, проверки обычного файла и размера `SetNonblock(fd, false)` возвращает исходный режим последующего чтения на том же дескрипторе. Сохранены no-follow цепочка, CLOEXEC, лимит, контрольная сумма, контекст и существующий порядок закрытия. Ошибка сброса режима возвращается до чтения с типизированной категорией `UnsafeObjectOrIO`.

| Таблица 1. Файл | SHA-256 до | SHA-256 после |
| --- | --- | --- |
| `internal/api/state_read_beneath_root_posix.go` | `40fd197685cb5a1679713eb86af3895f1756f943d8b88e577e4375c349fd27c5` | `c01a7e904964b378fc677178107ebf4c0882dabb03d78e5b81bc9f93aa14ad90` |
| `internal/api/state_read_beneath_root_posix_test.go` | `2c3ed60786d2bf0e8bd2b60b8d766bd2db57f03a26bc10b0a1df9c9d885de574` | `1adfc48ed356453c7f46dff9c63f9b90c007f536875466249a052baa885e4239` |

## Реальное выполнение

Существующая Ubuntu WSL2, Linux/amd64, Go 1.26.8; исходный `go.mod` (Go 1.26.2) и `go.sum`, существующий cache, `GOPROXY=off`, `GOSUMDB=off`, `GOTOOLCHAIN=local`, `-mod=readonly`. Изолированная короткая копия исходников и fixtures находятся на Linux tmpfs. `gofmt -d` обоих изменённых файлов: exit 0, stdout/stderr пусты. Пакет `internal/api` компилировался и исполнялся с его исходным TestMain.

| Таблица 2. Команда | Exit | Test PASS | Test FAIL | SKIP | Время Go-процесса, с |
| --- | ---: | ---: | ---: | ---: | ---: |
| red | 1 | 0 | 1 | 0 | 15.022 |
| ordinary | 0 | 44 | 0 | 0 | 10.870 |
| tagged | 0 | 44 | 0 | 0 | 11.437 |
| race | 0 | 2 | 0 | 0 | 40.651 |

`red`: исходный production + новый FIFO-тест, ровно один ожидаемый FAIL по исходному трёхсекундному пределу. После фиксации FAIL собственный rescue writer освободил старый blocking open; reader завершился, panic и внешний timeout отсутствуют. Сам тест занял 3.000 с; время команды включает компиляцию.

`ordinary` и `tagged` (`test_state_path_env`): в каждом режиме **11 корневых тестов + 33 подтеста**, все PASS. `race`: два затронутых корня, `-race`, существующий GCC, `CGO_ENABLED=1`, оба PASS. В остальных запусках `CGO_ENABLED=0`.

Новый тест наблюдает настоящий FIFO без писателя в успешной ветке, nil bytes, `UnsafeObjectOrIO/stat-final` после успешного `Fstat`, два реальных однократных успешных Close и join reader. Существующий regular-file тест проверяет `F_GETFL` перед чтением: `O_NONBLOCK` снят.

| Таблица 3. Корень в обоих режимах | Подтесты |
| --- | ---: |
| `TestReadClientConfigBackupBeneathRootNoFollowPolicy` | 5 |
| `TestReadStateBeneathRootRetainsPrimaryAndCloseFailures` | 6 |
| `TestReadStateBeneathRootParentCloseConsumedOnce` | 0 |
| `TestStateReadBeneathRootAbsenceRequiresOnlyMissing` | 7 |
| `TestReadStateBeneathRootMissingRetainsParentCloseFailure` | 0 |
| `TestCompleteStateReadCloseZeroesBytes` | 2 |
| `TestReadStateFileBeneathRootNoFollowPOSIXReadsVerifiedFinalHandle` | 0 |
| `TestReadStateFileBeneathRootNoFollowPOSIXRejectsFIFOWithoutWriter` | 0 |
| `TestReadStateFileBeneathRootNoFollowPOSIXSecurityMatrix` | 11 |
| `TestReadStateFileBeneathRootNoFollowPOSIXClosesDescriptorsOnEveryReturn` | 2 |
| `TestReadClientConfigBackupBeneathRootNoFollowPOSIXRejectsGrowthAfterStat` | 0 |

## Приёмка исходных владельцев и свидетельств

Все шесть Linux-команд удерживали исходный `Popen`: числовой exit получен, исходный процесс reaped, stdout/stderr достигли EOF и закрыты, собственная session/process group отсутствует после завершения. Ни work timeout, ни cleanup signal не потребовались. Исходный Windows→WSL command также вернул 0; штатный Windows owner подтвердил direct reaped, active zero, закрытие handles и обоих исходных readers. Внешний controller вернул 0, его captures закрыты. `git diff --check` вернул 0; до прогонов worktree был чист, после них изменены ровно два файла таблицы 1.

Исходные receipts и оба потока каждой команды сохранены на Wave и получены локально; byte counts и SHA-256 потоков перепроверены. Windows receipts восстановлены с исходными CRLF и совпали с хешами исходного root receiver.

- Linux receipt: 16842 байта, SHA-256 `453cc29d8c36f1ce233bc92441d4b8755590a5d685ba31a050e0704aaa035750`.
- Windows focused receipt: 45195 байт, SHA-256 `3a6699dae40233a43e536d0d1face8617485a954cfe5e0810a3139a3adb481ac`.

| Таблица 4. Исходный stdout | Байты | SHA-256 |
| --- | ---: | --- |
| `red.stdout` | 2004 | `e829ae553e057bc17d8c118a3dca27ac1323b4278d566a041c7d966080ed9c7c` |
| `ordinary.stdout` | 41473 | `849d35fb9bb0e22426cc3f130c6b44dd48f5d6098d95d4b4cedb3263c456a587` |
| `tagged.stdout` | 41478 | `1ebcc63617e354b86484d2d550fbb9f8bd4fc2f622b5205935451b0d842308a8` |
| `race.stdout` | 2318 | `d2e1d4eff68736f796aa58339625211f752b714f26e7d4ce62ac8f1115ddd732` |

## Границы результата

Это адресная приёмка reader на Linux/amd64, не полный API/CLI, Windows runtime, ARM64 или Rust. Закрытие доказано для исходных процессов, их потоков и собственных групп; отсутствие escaped descendants во всём PID namespace отдельно не проверялось. Общий Windows→WSL timeout/HOLD контракт не объявлен доказанным. Ошибка самого `SetNonblock` обработана fail-closed, но отдельный fault-injection этого syscall не выполнялся.

44 Test PASS записи в каждом режиме не являются 44 обязательными наблюдениями общей Producer19-квалификации и не закрывают их. Ранее принятые reader/Source52 результаты сохраняют исходную область. Новых обязательных полных прогонов из-за одной документации не назначено.

Два начальных preparation FAIL сохранены отдельно: отсутствовавший commit object и запрет lazy hydration blob в partial clone. После получения точного коммита и штатной same-origin материализации они были закрыты как подготовительные препятствия; функциональными FAIL или PASS они не переименованы. Installed Hub, Scheduler и пользовательские конфигурации не запускались и не менялись.
