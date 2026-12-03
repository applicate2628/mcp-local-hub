# Go 1.27.4 на Windows/AMD64: источники времени и нулевые дельты

Дата анализа: 2026-11-29. Область: новая C clock-кампания на восстановленном Source3ebe.

**Статически установлено:** в прочитанной реализации Go 1.27.4 обычные time.Now и time.Since используют shared interrupt time Windows; диагностические QueryPerformanceCounter (QPC) calls читают отдельный источник времени. Два одинаковых interrupt-time readings дают ровно нулевую длительность даже при выполнении работы между ними. Это механизм, совместимый с нулевыми samples, а не установленная причина каждого из семи исторических нулей.

Эта заметка не содержит результатов новых consumer-запусков. Официальные source hashes вычислены из полного текста релиза и проверены через Git blob identity. Затем закрытый native image/case freeze подтвердил побайтовое совпадение всех восьми source files и VERSION с этими официальными идентичностями; данные и original closure дополнительно проверены по локально полученной receipt, как описано в разделе 8. Абсолютные пути машины заменены ролью GOROOT.

## Содержание

1. [Область применимости и основания](#scope)
2. [Официальные исходники и точные идентичности](#pins)
3. [Цепочки Now, Since и Sub](#paths)
4. [Модель нулевой дельты и единицы](#zero-model)
5. [Wall clock и точное ожидание](#wall-sleep)
6. [Соответствие новой QPC-диагностике](#diagnostic)
7. [Допустимые выводы и границы доказательства](#limits)
8. [Привязка native source и происхождение review](#receiving)
9. [Первоисточники](#sources)

<a id="scope"></a>
## 1. Область применимости и основания

Рассматривается установленный GoRoot с VERSION, прочитанным как:

~~~text
go1.27.4
time 2026-11-02T20:36:20Z
~~~

Официальный tag go1.27.4 разрешён через GitHub API в commit **7b2881024c95a11ddb86663a616340aa3a88b67f**. Все ссылки на код ниже закреплены за этим commit, а не за меняющейся веткой. VERSION также получен из данного commit [9].

Применимость к новой сборке требует фактической привязки Go executable и GOROOT, GOOS=windows, GOARCH=amd64, отсутствия faketime build tag и выполнения consumer вне testing/synctest bubble. Планируемая C-сборка использует CGO_ENABLED=0 и не добавляет build tags. Рассмотренный consumer вызывает исходные Now/Since напрямую, не сериализует начальный Time и не переносит измерение в synctest bubble.

**Таблица 1. Разделение оснований и статусов.**

| Область | Что получено | Что этим не доказано |
|---|---|---|
| Установленные исходники | Адресные API reads; затем принятый native freeze с точным bytes/SHA-256/Git blob совпадением всех девяти файлов таблицы 2 | Совпадение всего установленного GOROOT за пределами этих девяти файлов |
| Официальный релиз | Полные тексты девяти файлов; UTF-8 byte count, Git blob SHA-1 и вычисленный SHA-256 | Идентичность установленного executable официальной бинарной поставке |
| Clock path | Конкретные функции, build constraints, shared-memory reads и integer arithmetic | Измеренный период обновления clock на данной машине |
| Новые четыре consumer-запуска | В основания этой заметки не включены | Прохождение новой runtime-кампании, её latency или число нулей |
| Семь исторических нулей | Сохраняются как прежние наблюдения | Индивидуальная причинная квалификация этих samples |

<a id="pins"></a>
## 2. Официальные исходники и точные идентичности

Для каждого официального текста вычислены:

- UTF-8 bytes с исходным конечным LF;
- SHA-256 этих bytes;
- Git blob SHA-1 по стандартному представлению: ASCII header "blob ", десятичная длина, NUL, затем bytes. Полученный SHA-1 совпал с blob ID, возвращённым GitHub API.

Первоначально шесть полных native text reads совпали с соответствующим официальным текстом после исключения одного конечного LF, который RDC text reader не возвращает. Для src/runtime/time.go сопоставлены первые 90 строк; для src/time/time.go — строки 1131–1570 и 1069–1078. Позднее root получил native byte hashes всех девяти файлов: каждый bytes/SHA-256/Git blob tuple совпал с независимо вычисленным официальным tuple. Эти native hashes происходят из принятого freeze, а не из текстового API-представления; см. раздел 8.

**Таблица 2. Официальные файлы commit 7b2881024c95a11ddb86663a616340aa3a88b67f; native freeze подтвердил те же bytes/SHA-256/Git blob для всех строк.**

| Файл относительно GOROOT | Bytes | Git blob SHA-1 | SHA-256 |
|---|---:|---|---|
| [src/runtime/time_windows_amd64.s](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/runtime/time_windows_amd64.s) [1] | 786 | d3fcf2e11ed7cb0b60ab53ec18edb8122d95cee5 | 637661f93b27e0b416ba78f7358c36fd3b5b54de3684edc10ad175615e1d446d |
| [src/runtime/sys_windows_amd64.s](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/runtime/sys_windows_amd64.s) [2] | 6,807 | e438599910f4ee06de9714f4b41d6581ffcacd80 | 24efe0d0cc1f7743cd4bfc889fbc6dabb73409bd865c7ec7a1e86eaa01863516 |
| [src/runtime/time_windows.h](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/runtime/time_windows.h) [3] | 753 | 7c2e65c328b82a1d8b8468e1271033b2a04eb661 | f50c5452a69fda66f7fbf895aa73c5d50de0cd24f7b285637fbaa6837c8f300c |
| [src/runtime/timeasm.go](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/runtime/timeasm.go) [4] | 418 | 0421388686a253fa4e19dd6d1ccf55f22f56886c | 5c060a9c53fedf7c36023bbac52589626972ecad66b43a9672f8985eb43a7344 |
| [src/runtime/time_nofake.go](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/runtime/time_nofake.go) [5] | 1,606 | 130ff12816628054cee84b9ae44017f4b1fefe4b | d42faad51f376b9d43b4944620b4208a24bcb48ce7c0d9ef1d7786e3467b1f42 |
| [src/runtime/time.go](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/runtime/time.go) [6] | 43,649 | 6c569b57c2f9c40911fa86d83321d50f8e7f0a7d | cf2ae4e953a3315c226499f553a8e8e1529d27ceac166b4fb75e8d7b3a4fa682 |
| [src/time/time.go](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/time/time.go) [7] | 63,257 | ca53848ae10721f6918ef0e745a476b4e60ee32b | 7d992810b162f65e02cea4d60fd0d90af59b3cafa2c8926ca08083d5c73451dc |
| [src/runtime/os_windows.go](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/runtime/os_windows.go) [8] | 42,045 | d89270bc4462cc041f86b426a0f990924d741fe6 | 958086f0d0e2376e136f0eb3b2cf34fbc831f72d662c301c50f9499818ccb8d9 |
| [VERSION](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/VERSION) [9] | 35 | 2a54d5251fd3f85feba83beb77569c4430239b17 | 28ff77ac2178f2faca8a4f535e60b1738e397c9086b3ecfc18c9955abe75634a |

<a id="paths"></a>
## 3. Цепочки Now, Since и Sub

**Таблица 3. Соответствие API, runtime и Windows reads.**

| Звено | Реализация и точка входа | Действие |
|---|---|---|
| Начало исходного RPC timer | time.Now, time/time.go, строка 1347 [7] | Получает wall и mono, сохраняет mono относительно startNano |
| Runtime bridge Now | runtime/time.go: time_runtimeNow, строка 17 [6] | Вне bubble вызывает time_now |
| Assembly binding | runtime/timeasm.go: time_now [4] | Linkname к time.now; constraint включает Windows и исключает faketime |
| Clock read для Now | runtime/time_windows_amd64.s: time·now [1] | Читает shared interrupt time и переводит его 100-ns units в ns |
| Конец исходного RPC timer | time.Since, time/time.go, строка 1227 [7] | При monotonic-компоненте вне bubble использует runtimeNano и subMono |
| Runtime bridge Since | runtime/time.go: time_runtimeNano, строка 39 [6] | Вне bubble вызывает nanotime |
| Non-fake wrapper | runtime/time_nofake.go: nanotime [5] | Вызывает nanotime1 |
| Clock read для Since | runtime/sys_windows_amd64.s: runtime·nanotime1, строка 200 [2] | Читает ту же shared interrupt-time величину и умножает на 100 |
| Разность двух Time | time.Time.Sub, строка 1198 [7] | Если обе величины имеют mono, вычитает их через subMono |
| Передача integer ns | Duration.Nanoseconds, строка 1072 [7] | Возвращает int64(d), не делит и не округляет |

Ключевой фрагмент time.now [1]:

~~~asm
MOVQ    $_INTERRUPT_TIME, DI
MOVQ    time_lo(DI), AX
IMULQ   $100, AX
MOVQ    AX, mono+16(FP)
~~~

nanotime1 использует тот же load и множитель, затем записывает return value [2]. Адреса в runtime/time_windows.h: interrupt time — 0x7ffe0008, system time — 0x7ffe0014. Для AMD64 выполняется один атомарный 64-битный load; отдельная проверка двух high words здесь не требуется [3].

Импорты QPC/QPF и wrappers windows_QueryPerformanceCounter/windows_QueryPerformanceFrequency присутствуют в os_windows.go. Однако рассмотренные Now/Since paths к ним не переходят. Само наличие QPC symbol в runtime не доказывает, что он обслуживает эти API [1, 2, 8].

<a id="zero-model"></a>
## 4. Модель нулевой дельты и единицы

### 4.1. Величины и предпосылки

Пусть \(t_a\) и \(t_b\) — физические моменты двух последовательных reads. Функция \(I(t)\) возвращает доступный в этот момент shared interrupt-time count. Это дискретное целое значение в единицах 100 ns; интервал его обновления не задаётся размером единицы.

Определим:

- \(I_a=I(t_a)\), \(I_b=I(t_b)\): целые counts;
- \(c=100\ \mathrm{ns/count}\): перевод единиц, реализованный IMULQ;
- \(S\): process startNano offset, в ns;
- \(M_a\): сохранённая monotonic-компонента начального Time, в ns;
- \(D\): возвращённая длительность, в ns.

Условия формул: обычный короткий замер вне fake clock и synctest bubble, исходный Time сохраняет mono, арифметика не попадает в saturating overflow branches.

### 4.2. Вывод из операций кода

Начальный Time хранит:

\[
M_a=cI_a-S. \tag{1}
\]

Since получает новое runtimeNano, вычитает startNano и исходную компоненту:

\[
D=(cI_b-S)-M_a
  =(cI_b-S)-(cI_a-S)
  =c(I_b-I_a). \tag{2}
\]

Переход основан на раскрытии скобок и сокращении одного process offset \(S\). Размерность: ns/count, умноженные на разность counts, дают ns.

Если оба reads видят один interrupt-time count:

\[
I_b=I_a \quad\Longrightarrow\quad D=0\ \mathrm{ns}. \tag{3}
\]

Duration.Nanoseconds сохраняет целое \(D\) без дополнительного округления [7]. Поэтому такой ноль возникает до JSON serialization и не требует ошибки float conversion.

Инициализация startNano с вычитанием единицы защищает начальную mono отметку от специального нуля. Она не обеспечивает положительность последующих разностей: \(S\) полностью сокращается в (2).

### 4.3. Что означает дискретность

Microsoft описывает interrupt time как count, обновляемый при clock interrupts. Единица 100 ns и период обновления — разные характеристики. Документация QueryInterruptTimePrecise отличает последнее tick-based значение от более точного чтения аппаратного времени [10, 11].

Схематическая модель \(I(t)\) со ступенями объясняет, почему физический интервал \(t_b-t_a>0\) совместим с результатом (3). Она не задаёт на этой машине постоянный шаг или период. Два reads по разные стороны обновления могут вернуть ненулевой шаг; наблюдаемый шаг может включать несколько пропущенных обновлений.

В этой заметке не измерены ни реальная длительность clock tick, ни её изменение при нагрузке. Число 15.625 ms нельзя присвоить каждому историческому нулю только по общим Windows docs.

<a id="wall-sleep"></a>
## 5. Wall clock и точное ожидание

Wall-часть time.now читает отдельный SYSTEM_TIME. Assembly вычитает смещение 116444736000000000 в 100-ns units, переводит значение в ns и разделяет Unix seconds/nanoseconds [1]. Это преобразование календарной эпохи; оно не участвует в формуле (2).

Для текущего consumer начальный Time напрямую сохраняется для Since. Он не превращается в serialized wall timestamp. Поэтому корректировки wall time не являются механизмом его обычного rpc_ns path [7].

Runtime отдельно выбирает механизм ожидания. initHighResTimer пробует CREATE_WAITABLE_TIMER_HIGH_RESOLUTION; при успехе osRelax не вызывает timeBeginPeriod. Fallback-ветка использует timeBeginPeriod(1)/timeEndPeriod(1) [8].

Это условная логика исходника. Фактическое haveHighResTimer конкретного процесса здесь не наблюдалось. Высокоточное ожидание может сосуществовать с рассмотренным shared-memory clock read: sleep implementation не заменяет time.now/nanotime1.

Microsoft отдельно указывает, что изменение periodic timer resolution не улучшает точность QPC [12]. Эта заметка не предлагает менять timer resolution, affinity или clock API в измеряемом consumer.

<a id="diagnostic"></a>
## 6. Соответствие новой QPC-диагностике

Candidate оставляет исходный timer и RPC loop неизменными. Порядок операций: Go origin-relative read, QPC before, исходный Now, RPC loop, исходный Since, QPC after, Go origin-relative read. Дополнительные серии read_costs и transitions выполняются после получения исходных владельцев закрытыми; QPC brackets самого RPC собираются во время case [14].

**Таблица 4. Поля diagnostic и их смысл.**

| Наблюдение | Источник | Интерпретация |
|---|---|---|
| rpc_ns | Исходные Now/Since | Разность interrupt-time readings по (2), включая допустимый ноль |
| qpc_before / qpc_after | Прямые QPC calls | Отдельный enclosing interval, содержащий Go timer reads и RPC loop |
| go_origin_before_ns / go_origin_after_ns | Since одного clock.origin | Наблюдения того же Go monotonic path относительно общей исходной точки |
| 32 empty-timer probes каждого вида | QPC brackets вокруг выбранных Go reads | Наблюдаемые costs и zeros; не гарантированная поправка для вычитания |
| Transition samples | Go origin-relative reads с QPC brackets | Наблюдаемые плато/переходы при ограниченном числе samples |
| qpc_frequency_hz | Один QPF result процесса | Масштаб ticks в секунды; не непосредственно hardware oscillator frequency |

Пусть \(q_a,q_b\) — signed integer QPC readings в ticks, а \(f>0\) — QPF frequency в ticks/s. При допустимом порядке получаем:

\[
\Delta q=q_b-q_a,\qquad
\Delta t_{\mathrm{QPC}}=\frac{\Delta q}{f}\ \mathrm{s}. \tag{4}
\]

Для вывода в ns используется рациональное значение \(10^9\Delta q/f\). Вычислять difference и сохранять исходные integers следует до преобразования единиц; если нужен целочисленный результат, необходимо явно сохранить или описать остаток деления. Float64/JavaScript Number не должен быть промежуточным хранилищем 64-битных counters [13].

Положительный QPC envelope вместе с rpc_ns=0 и плоскими Go origin readings допустим. Это не означает, что RPC не выполнялся, и не является несогласованностью original/diagnostic receipts.

Enclosing QPC interval включает Go timer reads и не является выделенной чистой RPC latency. 1-ms requested pauses и 50-ms requested observation window остаются запросами, подверженными scheduling overshoot. Минимальный observed step не устанавливает аппаратный quantum; фиксированное число samples не исключает пропущенные updates [14].

QPC не синхронизирован с wall-clock UTC; QPF frequency фиксируется при boot. Calls candidate последовательны в goroutine, однако goroutine не закреплена за одним OS thread. Для разных threads Microsoft отмечает ±1-tick ambiguity порядка. Поэтому одиночный tick не следует описывать как доказательство строгого физического порядка [13].

<a id="limits"></a>
## 7. Допустимые выводы и границы доказательства

### 7.1. Статически установленное

Таблица 3 и формулы (1)–(3) устанавливают конкретный clock path и механизм равных readings. Nanoseconds не добавляет деление или округление. QPC в новой диагностике читается отдельно.

Формулировка, поддержанная этими данными: **у установленной реализации есть прямой механизм нулевого измеренного интервала для работы, попавшей между обновлениями interrupt time**.

### 7.2. Фактические новые измерения

Приёмка новой серии остаётся за её собственными original receipts и oracle. Требуются четыре consumers в порядке Go–Rust–Rust–Go, полный output, совпадающие Source/helper/mark/case/RPC поля, отсутствие clock-query failures и исходное terminal receiving [14].

Нулевая Go duration не должна сама по себе превращать принятую receipt в FAIL. Все raw zeros сохраняются; overhead не вычитается. Counter failure, reversed order и sample-cap без достаточных transitions сохраняют предусмотренные failure/inconclusive различия.

Новые samples смогут показать наблюдаемое совместное поведение Go clock и QPC в новой серии. Эта заметка не содержит их чисел и не объявляет новые consumers прошедшими.

### 7.3. Семь исторических нулей

Исторические samples и их прежние статусы остаются неизменными. Новая source interpretation не привязывает каждому старому замеру конкретную tick boundary, clock state или аппаратное событие.

Не установлены: индивидуальная причина старых семи нулей, hardware quantum из observed minimum step, performance improvement, общая Go/Rust equivalence или основание для adoption. Reader #627 и conditional a217 findings этой заметкой не квалифицируются [14].

<a id="receiving"></a>
## 8. Привязка native source и происхождение review

Image-build observed_files первоначально включал time_windows_amd64.s, sys_windows_amd64.s, os_windows.go и time/time.go. Последующий image/case freeze получил все восемь source files таблицы 2 и VERSION. Его полный manifest имеет schema c-clock-frozen-native-inputs-v1, status INPUTS_FROZEN и go_source_release_commit 7b2881024c95a11ddb86663a616340aa3a88b67f. Массив go_official_texts содержит девять exact native tuples; каждый независимо сопоставлен с официальным полным UTF-8 текстом таблицы 2.

**Таблица 5. Принятые native freeze artifacts.**

| Артефакт | Bytes | SHA-256 | Получение |
|---|---:|---|---|
| Frozen input manifest | 6,810 | dedce99d70a96578c20ac9953559d9e91bcfe30d1334e566b7f48ff193c650ae | Exact JSON с конечным LF; hash совпадает с freeze stdout |
| Original native freeze receipt | 22,155 | 7b57676efe1a840258c53f73f94de3508dfc5b2225cb5b237bcddbc092b5a858 | Exact CRLF JSON с конечным CRLF; hash совпадает с original root receiving |

Проверка использовала локально полученные inputs-images-freeze-local.json: перенос через text reader снимал конечный перевод строки, поэтому original representations восстановлены только по подтверждающим hashes таблицы 5. Native receipt имеет PASS, две завершённые команды и четыре полностью полученных output streams. Для обеих команд исходный process reaped, active zero, handles closed; original readers joined, EOF получен, capture и pipe closes завершены, lifecycle CLOSED. Original controller завершился с exit 0, был reaped и закрыл свои capture handles.

Это адресное закрепление toolchain inputs. Manifest на момент freeze отдельно фиксирует consumer_runs_performed=false, поэтому source-byte match не выдаётся за runtime-квалификацию. Условия фактической сборки — executable/GOROOT, GOOS/GOARCH, flags и overlay — связаны existing image/frozen manifest. Дополнительный native probe для этих source hashes не нужен.

Анализ выполнен внутренним агентом a_next_contract через адресные read-only API reads и публичные первоисточники. Root самостоятельно читает первоисточники и получает native closure. Независимый parser review и результаты native execution относятся к отдельным артефактам. Внешнее review и нераскрытый runtime model profile не заявляются.

<a id="sources"></a>
## 9. Первоисточники

1. Go: [runtime/time_windows_amd64.s, exact release commit](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/runtime/time_windows_amd64.s).
2. Go: [runtime/sys_windows_amd64.s, exact release commit](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/runtime/sys_windows_amd64.s).
3. Go: [runtime/time_windows.h, exact release commit](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/runtime/time_windows.h).
4. Go: [runtime/timeasm.go, exact release commit](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/runtime/timeasm.go).
5. Go: [runtime/time_nofake.go, exact release commit](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/runtime/time_nofake.go).
6. Go: [runtime/time.go, exact release commit](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/runtime/time.go).
7. Go: [time/time.go, exact release commit](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/time/time.go).
8. Go: [runtime/os_windows.go, exact release commit](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/src/runtime/os_windows.go).
9. Go: [VERSION, exact release commit](https://github.com/golang/go/blob/7b2881024c95a11ddb86663a616340aa3a88b67f/VERSION); [tag resolution API](https://api.github.com/repos/golang/go/git/ref/tags/go1.27.4).
10. Microsoft: [Interrupt Time](https://learn.microsoft.com/en-us/windows/win32/sysinfo/interrupt-time).
11. Microsoft: [QueryInterruptTimePrecise](https://learn.microsoft.com/en-us/windows/win32/api/realtimeapiset/nf-realtimeapiset-queryinterrupttimeprecise).
12. Microsoft: [timeBeginPeriod](https://learn.microsoft.com/en-us/windows/win32/api/timeapi/nf-timeapi-timebeginperiod).
13. Microsoft: [Acquiring high-resolution time stamps](https://learn.microsoft.com/en-us/windows/win32/sysinfo/acquiring-high-resolution-time-stamps), в частности integer conversion, QPC/QPF semantics и cross-thread tick ambiguity.
14. C: [published clock diagnostic and oracle contract](https://github.com/applicate2628/mcp-local-hub/blob/785c49dd2bc63a969318fe822b0b14652c25ce38/experiments/rust-process-owner/ffi/verification/stdio-consumer-2026-11-26/continuation-363b/clock-diagnostic-20261129/README.md); [oracle-plan.json](https://github.com/applicate2628/mcp-local-hub/blob/785c49dd2bc63a969318fe822b0b14652c25ce38/experiments/rust-process-owner/ffi/verification/stdio-consumer-2026-11-26/continuation-363b/clock-diagnostic-20261129/oracle-plan.json). Fresh-DLL derivative меняет только rustAdoptionDLLSHA; clock operations остаются исходными.

