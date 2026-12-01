# Воспроизводимый source recipe A + recovery

## Содержание

1. [Зафиксированные входы](#1-зафиксированные-входы)
2. [Единственная ручная дельта](#2-единственная-ручная-дельта)
3. [Последовательность и критерии](#3-последовательность-и-критерии)
4. [Применимость](#4-применимость)

## 1. Зафиксированные входы

**Таблица 1. Git objects.**

| Роль | Exact object |
|---|---|
| A parent | `004c54b8f564d9cd93a9662a1f8def4f56bbc3d5` |
| Recovery parent | `9566953d00ba509686caff50ff050bad405731ce` |
| Merge-base | `b74b15b7d85516cc75779b09484c0f7f24908f15` |
| Automatic merge tree | `6f6d68faaa397bef41e8bc2a50653c10cec724c1` |
| Adapted tree | `11d21ebc1133e91755af9131fc64d03071c9f6c4` |
| Observed private commit | `2730871e9e806201a95bc2ebe4d70b675ab34c93` |

Числа получены original native кампаниями observation/recovery/focused, а не выведены из имён PR. Private commit имеет ровно два parent в указанном порядке. Production sources берутся из этих parents; evidence packet не копирует их повторно в самостоятельную A-ветку.

## 2. Единственная ручная дельта

После automatic merge удалить ровно одну строку из `internal/api/supervisor_intent_lock_ownership_test.go`:

```text
	"internal/api/secrets_init_recovery.go:method:*secretsInitRecoveryOwner.locked":                  1,
```

Строка больше не описывает самостоятельный raw-lock owner после включения recovery implementation. `census-composition.patch` содержит точный unified diff. Исходный файл: 18 685 B, SHA-256 `d5b22597fc78a9304ac9c630adb759932cd430afae7568e241a5812eff853e47`. Итог: 18 583 B, SHA-256 `968c875951ed3a1a8f2d4e1a3207dad504d18129cd027c1df8feb529e28f751e`. Единственная удалённая строка занимает 102 B с исходным LF; остальные байты совпадают.

Два recovery operands перед адаптацией дополнительно проверены оригинальным native command:

| Path | SHA-256 |
|---|---|
| `internal/api/secrets_init_recovery.go` | `f40c60a79affd1e9c1cb9b61a93c870eea2edec0899cf4c7766169aa1dfe3caf` |
| `internal/api/secrets_init_recovery_lock_test.go` | `db8569cfede6f1a265d1bd5935f62d2d6c010885780be5bc27b57b3d3ce1f4b1` |

## 3. Последовательность и критерии

Ниже документирован рецепт для уже согласованной изолированной рабочей копии. Подготовка этого документа не исполняет эти команды, не создаёт новый commit и не разрешает изменения чужой checkout.

```text
git merge-base 004c54b8f564d9cd93a9662a1f8def4f56bbc3d5 9566953d00ba509686caff50ff050bad405731ce
git merge-tree --write-tree 004c54b8f564d9cd93a9662a1f8def4f56bbc3d5 9566953d00ba509686caff50ff050bad405731ce
```

Полученные object IDs должны совпасть с таблицей 1. В изолированной checkout A parent исходный native workflow материализовал merge без commit; `git write-tree` дал automatic tree. После проверки preimage и двух recovery operands применена только § 2 дельта, staged этот один файл и снова получен `git write-tree` — adapted tree. Исходный controller затем создал private commit с обоими parents. Source status после focused test был пуст.

Full final tree представлен в `source-final-tree.tsv`: mode/type/Git blob/path строки из captured `git ls-tree -r -z`, с явной обратимой заменой NUL на LF. Он содержит 3 484 пути. `source-snapshot.json` описывает SHA-256 тех же путей после успешного source export; source epoch — `0b3fa46ac416fcd00601089ad075ba778123e964e10bb47d2a0473bb39c75f2c`. Snapshot hash/epoch — отдельные original operands и не являются Git tree ID.

Точный focused selector, argv и 2 JSON traces сохранены в `execution-receipt.json` и `campaign-index.json`. Каждый режим содержит 4 корневых теста + 6 подтестов + 1 package PASS, без FAIL/SKIP.

## 4. Применимость

Рецепт фиксирует содержимое исходников. Воспроизведение идентичного commit ID дополнительно требует original author/committer metadata и сообщения; новый commit с тем же tree имеет другой ID при изменении metadata. Ни один более новый head не подставляется за указанный operand без новой source binding.

Адресная пара не охватывает все домены полного V4 Product. Она не заменяет Source52/full-composition reconciliation и не доказывает совместимость scoped V1 marked candidate с установленным 0.4.67. Последующее full-source продолжение требует самостоятельного exact tree/epoch, build contract и acceptance. Уже полученные результаты не теряются и не расширяют свою область автоматически.
