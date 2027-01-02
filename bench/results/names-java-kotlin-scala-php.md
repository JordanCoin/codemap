# File links in Java, Kotlin, Scala and PHP

2027-01-02. "Before" is v4.11.0, "after" the first name resolver. An edge is `source file -> target file`, as in the [README](../README.md); every edge was counted, none sampled. Recall = real links codemap found. Precision = codemap's links that are in the truth.

How to repeat a row: build the truth with the generator named below, print codemap's links with `go run ./bench/edges REPO`, and compare the two over the files the generator lists.

The kept-aside repositories were first scored before the two fixes made from ktor and nextcloud, and again after them. The numbers are from the second time.

## Java (truth: `bench/truth/JavaRefs.java`, javac)

| repo | commit | role | real links | recall before | recall | precision | recall, types named in the source |
|---|---|---|---:|---:|---:|---:|---:|
| apache/kafka | e812a629dcef | tuned on | 61,186 | 0.000 | 0.934 | 0.997 | 0.990 |
| jenkinsci/jenkins | ee905cc22f5f | kept aside | 12,058 | 0.000 | 0.901 | 0.985 | 0.993 |
| netty/netty | 7f141a0f681e | kept aside | 32,170 | 0.000 | 0.849 | 0.994 | 0.992 |
| keycloak/keycloak | f78307e71a28 | kept aside | 88,018 | 0.000 | 0.794 | 0.989 | 0.976 |

What is missing is nearly all members used without naming their type, as in `order.total()` where `order` came from another call. In keycloak several modules declare the same full class name; codemap picks the nearest.

## PHP (truth: `bench/truth/php.php`, nikic/php-parser)

| repo | commit | role | real links | recall before | recall | precision |
|---|---|---|---:|---:|---:|---:|
| koel/koel | 40183acccbbb | tuned on | 6,020 | 0.000 | 1.000 | 0.999 |
| nextcloud/server | 6292bf7f6a19 | misses read, then fixed | 35,891 | 0.000 | 0.990 | 1.000 |
| filamentphp/filament | d3ae81bdc91b | kept aside | 10,591 | 0.000 | 1.000 | 0.999 |
| BookStackApp/BookStack | 173fd868bc41 | kept aside | 2,826 | 0.000 | 0.999 | 0.999 |
| laravel/framework | 3ef6e1206351 | kept aside | 12,496 | 0.002 | 1.000 | 0.995 |

The truth holds the classes and functions a file names, not members reached through a variable. In nextcloud, most of the rest are files in folders named `build`, which codemap skips.

## Kotlin and Scala (truth: `bench/truth/ClassRefs.java`, the project's published class files)

| repo | commit | role | real links | recall before | precision before | recall | precision |
|---|---|---|---:|---:|---:|---:|---:|
| square/okhttp | be5151ac3b63 | tuned on | 732 | 0.402 | 0.862 | 0.862 | 0.874 |
| ktorio/ktor | 067d3dbf9e2d | misses read, then fixed | 1,776 | 0.002 | – | 0.649 | 0.894 |
| apache/pekko | 49a926225a25 | tuned on | 3,419 | 0.130 | 0.567 | 0.741 | 0.850 |
| Kotlin/kotlinx.coroutines | c4b492a719ab | kept aside | 555 | 0.002 | – | 0.733 | 0.697 |
| detekt/detekt | 046263730eb5 | kept aside | 1,243 | 0.636 | 0.868 | 0.875 | 0.868 |
| zio/zio | 4f5160711b6a | kept aside | 1,002 | 0.034 | – | 0.786 | 0.873 |
| typelevel/cats | 32a50dcfad9d | kept aside | 2,331 | 0.025 | – | 0.468 | 0.983 |

- Precision is a lower bound. Class files do not hold annotations, unused imports or inlined constants. Of the 1,154 links that are not in the truth, 2 name nothing that the target file declares.
- Cats is low because Scala finds implicits without the source naming them.

## Languages this change does not touch

The `fresh` group of the manifest: repositories no fix was tuned on, scored with the same code as v4.11.0.

| language | repo | real links | recall | precision | note |
|---|---|---:|---:|---:|---|
| Go | caddy | 5,166 | 1.000 | 1.000 | |
| Go | hugo | 7,505 | 1.000 | 1.000 | |
| Go | grafana | 87,836 | 1.000 | 1.000 | |
| TypeScript | directus | 6,872 | 1.000 | 1.000 | |
| TypeScript | immich | 3,908 | 0.999 | 0.951 | |
| TypeScript | vite | 1,238 | 0.960 | 0.997 | |
| JavaScript | Ghost | 2,611 | 0.999 | 0.928 | its dependencies did not install |
| JavaScript | svelte | 3,344 | 0.550 | 0.940 | see below |
| Python | django | 8,055 | 1.000 | 0.883 | see below |
| Python | celery | 1,328 | 1.000 | 0.970 | |
| Python | scrapy | 2,418 | 1.000 | 1.000 | |

- **svelte:** `import 'svelte'` inside the repository has one target for browsers and another for servers in `package.json`. codemap links neither file, and 1,442 of its 1,504 misses are this one target.
- **django:** 1,065 of the 1,068 extra links are imports written in the source, such as `from .utils import x`. The generator does not resolve them in `tests/`, whose folders do not form an installed package.
- paperless-ngx and home-assistant/core could not be installed, so their truth is too small to score against (334 and 938 links). Rust (helix, zellij) was not run: the machine ran out of disk.
