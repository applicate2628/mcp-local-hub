# Проверка свидетельств и границы результата

## Содержание

1. [Приём первичных данных](#1-приём-первичных-данных)
2. [Проекция](#2-проекция)
3. [Source и build](#3-source-и-build)
4. [Identity erratum](#4-identity-erratum)
5. [Сохранённые исключения](#5-сохранённые-исключения)

## 1. Приём первичных данных

Файл `receiving-provenance.json` связывает пять сохранённых local packet objects, их reports/manifests и отдельные original receipts. Допуск выполнялся по заранее переданным receipt SHA-256 после сообщения original owner о CLOSED. Actual RDC responses сохранены полностью, включая отдельные running acknowledgements и первоначальный binary-unsupported ответ. Повторных native запусков data receiver не выполнял.

Для каждого обычного command проверены exact argv/cwd, bound exit, original process reap/active-zero/handle-close, retained/readers joined/EOF/pipe-close/capture-close, размер и SHA-256 обоих потоков. Конфигурация связана с `config_sha256` исходного receipt; source HEAD проверен по исходному head capture. PASS campaign не заменяет фазовую проверку source, inventory, Go selector или build metadata.

Обычный shared receiver сохранён неизменным: SHA-256 `e33d9bb700a0d648f1635f56b38a9b943b75561bc5d5c2d8197f3749bb890e7f`. Точные DATA-профили для timeout, controller-before-step failure и separate admin closure применяются только к закреплённому original receipt; они не ослабляют общий профиль. Чтение и сравнение JSON/bytes не исполняет полученные программы.

RDC возвращает text view. Допускаются только явно ограниченные варианты UTF-8/EOL с единственным совпадением исходных SHA и размера. Source NUL stream получен отдельным base64-файлом после CLOSED; strict decoding и повторное `base64.encodebytes` дали точные original bytes и 3 484 NUL-разделителя. Original binary-unsupported ответ сохранён. Для partial source JSON ровно 1 982 parsed-view `mtime_ns` значения были округлены binary64; raw десятичные числа сохранены, exact JSON разобран целочисленно. Все остальные поля, типы и значения сопоставлены. В публичном snapshot используются исходные raw-derived значения.

Поле `step_inputs` означает фактически наблюдённый набор указанных файлов на каждом шаге. Оно не означает все транзитивные зависимости. `env` в config содержит configured overrides, не полный inherited environment и не environment работающего Product.

## 2. Проекция

`execution-receipt.json` — рекурсивная literal-role проекция отдельного frozen original object. Порядок замен задан в локальном payload; public descriptors сохраняют role, смысл, exact original prefix length/SHA и count. Сначала заменяются выделенные целые большие operands, затем длинные path roles и их реальные escaped/case variants. Никакого произвольного удаления, перестановки, повторного кодирования ради обхода gate или изменения политики не выполнялось.

Whole-text operand roles — явные ссылки на отдельные source inventories/tree/snapshot. Для source tree TSV описана биекция NUL↔LF при доказанном отсутствии исходных LF. Base64 transport восстанавливается из NUL tree тем же `base64.encodebytes`. Native original hashes относятся к исходным bytes; public hashes вычислены заново для всех файлов.

Native originals, private snapshots и actual tool responses не заменены публичными проекциями. Публичные скрипты с path roles не объявлены исполненными или непосредственно runnable: их исходный native pin и точные substitutions записаны отдельно. Source role mapping не меняет сам производственный код и не предоставляет permissions на installed actions.

`artifact-bindings.json` связывает все остальные файлы. Внешний reviewed index включает и сам manifest, поэтому проверка публикации должна охватывать весь точный index, а не только число новых Git blobs. Последующие gate, push и GitHub readback являются отдельным этапом root и здесь заранее не объявлены.

## 3. Source и build

Два фактически наблюдённых parent — A `004c54b8…` и recovery `9566953d…`. Native merge-base и clean automatic merge tree получены до source adaptation. Единственная ручная census дельта удаляет obsolete raw owner; exact pre/post sizes и hashes проверены локально по ранее retained source operands и согласованы с original native command. Остальные байты файла сохранены. Focused default/tagged traces связаны с окончательным private HEAD/tree, а не с direct unadapted merge.

Source snapshot 3 484 файлов соответствует captured final Git table по множеству путей. Он не объявляется полным описанием compiler/runtime cache/network dependencies. Source v1 timeout, partial inventory и успешный v2 представлены раздельно. Marked builder v1/v2 failures не переименованы; v3 использует исходный builder с корректным runtime и caller CWD. Сборка получена, но не установлена.

Раннее ошибочное полное описание installed layout не следует из scoped observer. Build identity V1 версии 0.4.65 на private273 не является совместимой заменой установленного Product V4 версии 0.4.67. Source52 registry/capsule служат историческими первичными ориентирами для последующего полного состава; их старый PASS не переносится на будущий source автоматически.

## 4. Identity erratum

Frozen V1 observer действительно не нашёл root `windows-product-identity.json`; этот exact результат сохранён. Он не проверял nested V2 путь. Новый getter получил metadata pins оригинальных nested identity/runtime index, сравнил before/after и связь с двумя исходными images. Это исправляет обобщение об отсутствии identity, не изменяя старые raw captures.

Original nested identity SHA: `077b6eb8f66e4986b32a9f827ee858a3529454432dee5ee324a3d94b7d1305cb`; runtime index SHA: `7f5561da5892891bcf622bd831a95500008b7fdca0cf1649982eb32f9e9170bb`. Private copies и supplement-manifest contents не передавались. Полное runtime tree, original build issuer и полный V4 backup остаются за границей этого набора.

## 5. Сохранённые исключения

**Materialize v1:** ordinary FAIL/UNKNOWN и позднейшее physical CLOSED — разные документы. Два failed streams измерены позже отдельной закрытой диагностикой и помечены postclosure; не получают вымышленных original hashes.

**Runtime admission v1:** controller завершился до первого configured step из-за отсутствующего executable path. Head command имеет два настоящих CLOSED streams; отсутствующие `step_inputs`/`steps_received` сохранены как отсутствующие.

**Runtime admission v2:** failed child creation имеет `captures_measured=false`, пустой original `io`, `quiescence_state=unknown` и отсутствующие stream hashes. Никаких пустых stream files вместо отсутствующих не создано. Original physical record остаётся UNKNOWN. Отдельный административный journal подтверждает действие только с retained own worker handle, exact image/argv/birth, повторную проверку identity, exit197/wait/close. Actual original parent позже получил exit197/reaped/capture-close. Эти последующие факты не переводят старую ordinary qualification в PASS/CLOSED.

**Source prepare v1:** timeout 240 s имеет исходные Job termination/reap/active-zero/closed readers и два exact zero-byte streams; он остаётся FAIL_CLOSED/source_unqualified. Это отличается от предыдущего случая с несуществующими streams.

**Installed observation:** `absence_proved=false`, lifecycle authority отсутствует. Стабильность выбранных file/audit metadata не даёт права прекращать процессы, изменять Scheduler/Policy, запускать Product или заменять его identity. Все такие сценарии требуют собственного разрешённого native этапа с точными original receipts.
