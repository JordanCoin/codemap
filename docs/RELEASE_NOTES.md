codemap now follows file links in Java, PHP, Kotlin and Scala. Before, `--importers`, `--deps` and `blast-radius` found almost none of them in Java and PHP.

## File links in Java, PHP, Kotlin and Scala

These languages name classes, not files. codemap now links a file to the files that declare the classes and top-level functions it names.

| | Repositories checked | Real links found, before | Now | Reported links that are real |
|---|---|---|---|---|
| PHP | 5 | 0% | 99 to 100% | 99 to 100% |
| Java | 4 | 0% | 79 to 93% | 98 to 100% |
| Kotlin | 4 | 0 to 64% | 65 to 88% | at least 70 to 89% |
| Scala | 3 | 3 to 13% | 47 to 79% | at least 85 to 98% |

Ten of the 16 repositories were kept aside until the code was written. The real links come from each language's own tools. [Every repository and its numbers](https://github.com/JordanCoin/codemap/blob/main/bench/results/names-java-kotlin-scala-php.md).

**What it still misses:** a member used without naming its type, such as `order.total()`, Scala implicits, and classes named only in a string or a config file. The coverage line says so next to each answer, so "no files import this" is not proof that a class is unused.

## Upgrade

```bash
brew upgrade codemap
scoop update codemap
```
