# Performance

What config costs a program, and what is left of each cost and why. The figures
compare v0.9.1 on toml v0.16.0 with v0.8.1 on toml v0.13.0.

## How it is measured

- `bench_test.go` runs over the shapes of `internal/bench`: a terminal's settings
  (forty paths and the 1 KB file that sets them) and generated schemas of 10 to
  1,000 paths. `BenchmarkToml` is the floor a Build with a file is held to: the
  same file read and decoded by toml alone.
- `internal/bench/measure.sh` counts what a benchmark cannot: the bytes config
  adds to a stripped binary (`internal/bench/probe`, one program per build tag),
  what runs before `main`, a start, a store's system calls and a watcher's minute
  at rest.
- The readings below are of linux/amd64 and Go 1.27 on one pinned core: medians
  of five rounds rotated among v0.8.1, a second copy of v0.8.1 and v0.9.1. The
  two copies of v0.8.1 read 0.5% apart at the median, 1.8% at most. The times
  were taken before the release's last additions (the marks, a refusal's place,
  the upgrade options, the watcher's check); taken again on the final tree in
  eight rounds on a noisier machine, the bytes and allocations are those below
  and each time, set against v0.8.1's in the same rounds, is within 4% of the
  table's ratio or under it.

## Time, bytes and allocations

```
                              v0.8.1      bytes  allocs      v0.9.1      bytes  allocs
Toml/terminal                32.8 us     10,168     202     23.5 us     10,024     105
Toml/paths=10                10.7 us      3,728      48      8.6 us      3,712      33
Toml/paths=40                30.0 us     10,072     162     21.9 us      9,944      98
Toml/paths=200                137 us     48,936     782     98.1 us     47,976     446
Toml/paths=1000               661 us    238,267   3,830      471 us    233,162   2,140
Build/terminal/none           170 us     61,000     610     18.3 us     10,152     129
Build/terminal/file           308 us    106,440   1,466     61.2 us     24,617     257
Build/terminal/env            223 us     90,224     953     36.8 us     16,216     193
Build/terminal/args           182 us     64,288     676     21.6 us     11,384     147
Build/paths=10/none          32.2 us     18,384     199      6.2 us      4,376      48
Build/paths=10/file          65.9 us     30,832     425     20.8 us     10,102      95
Build/paths=10/env           51.9 us     30,104     326     18.5 us      9,336      78
Build/paths=10/args          38.5 us     20,928     254      8.5 us      5,384      63
Build/paths=40/none           162 us     70,536     619     18.1 us     11,320     141
Build/paths=40/file           280 us    114,560   1,419     56.5 us     25,772     268
Build/paths=40/env            225 us    107,360   1,100     45.0 us     24,203     251
Build/paths=40/args           191 us     82,936     827     28.2 us     16,128     192
Build/paths=200/none         1.70 ms    317,624   2,791     81.2 us     44,835     642
Build/paths=200/file         2.24 ms    527,594   6,630      257 us    110,104   1,202
Build/paths=200/env          1.97 ms    482,768   5,105      181 us     90,679   1,120
Build/paths=200/args         1.87 ms    381,608   3,761      129 us     67,819     865
Build/paths=1000/none        28.0 ms  1,979,811  13,559      413 us    284,585   3,128
Build/paths=1000/file        32.3 ms  3,102,292  32,468     1.30 ms    601,766   5,804
Build/paths=1000/env         30.1 ms  2,795,044  25,003      880 us    473,719   5,414
Build/paths=1000/args        28.4 ms  2,276,565  18,297      632 us    389,285   4,195
Take                          317 us    119,577   1,818     60.8 us     32,640     276
LoadUpgraded                 1.10 ms    404,765   6,755      198 us     83,283     591
Read/Get/int                   92 ns         16       2       29 ns          0       0
Read/Get/string               128 ns         32       2       29 ns          0       0
Read/Get/list                 1.9 us        584      28      265 ns        152       2
Read/Get/map                  1.8 us        728      27      422 ns        336       2
Read/GetTyped/int             304 ns         40       5       42 ns          0       0
Read/GetTyped/string          287 ns         64       4       46 ns          0       0
Read/GetTyped/duration        294 ns         48       4       75 ns          0       0
Read/Scan                    23.1 us      7,208      99      6.0 us      1,480      14
Read/AsStruct                14.3 us      3,560     109      3.6 us      1,464      12
Set                           5.8 us      6,488      20      2.2 us      5,352       7
LoadFile/1KB                  138 us     57,312     927     46.5 us     21,880     143
LoadFile/64KB                2.98 ms  1,294,909  26,720      822 us    396,784   1,528
LoadFile/1MiB                51.9 ms 20,264,686 408,501     14.4 ms  5,967,380  21,907
Document/Upgrade              875 us    418,752   6,158      335 us    195,802   1,193
Document/UpgradeClean         460 us    209,224   3,229     53.3 us     34,480     143
Document/WriteUpgrade         886 us    422,080   6,161      338 us    199,132   1,196
Document/Persist              253 us    127,424   1,720     82.9 us     56,328     289
Document/Save                 937 us    189,901   3,089      579 us     63,874     554
Poll                          8.0 us      3,556      22      5.7 us      2,252      16
PollStat                           -          -       -      730 ns        272       2
```

`Poll` is a poll that reads (`CheckContent`), `PollStat` the default poll of a
file at rest. `Take` is a start with no Builder: `New`, `RegisterStruct`, `LoadStore`, a `Scan`
into a map and `UnknownKeys`. `LoadUpgraded` is a Build with a template and a
typed validator, then `LoadUpgraded` of a document that needs nothing and
`AsStruct`. `Document/Save` is two syncs to disk, which no cut touches.

The heap a built Config holds, its file loaded:

```
Rest/terminal                 25,089 -> 14,513 bytes a Config
Rest/paths=40                 25,252 -> 13,652 bytes a Config
Rest/paths=1000              657,799 -> 360,516 bytes a Config
```

## A Build of forty paths

`Build/terminal/file` takes 2.6 times what toml alone takes to read and decode
the same file, where v0.8.1 took 9.4 times. By part, from a CPU profile:

```
toml's parse of the document     16.7 us
the file's read                   5.4 us  stat, open, fstat, two reads, fstat, close
registration of the forty paths  12.4 us  a path, its default and its tables: what Get,
                                          Set, the sources and precedence stand on
the walk of the document's keys   6.9 us  every key matched to a path, the unknown named
admission                         7.5 us  each value judged by its path's type
the source's replacement          3.5 us  the values and each effective value written
the judgment and the swap         1.0 us  required paths, validators, the state swapped
the target's fill                 7.1 us  each effective value decoded into the struct
Build's own                       2.0 us  options, an empty environment and command line
```

The parse and the read are toml's own cost too. Of the rest, the fill decodes
again what admission converted to judge ([to do](todo.md)); every other part is
work toml's decode does not do. Allocation is 18% of the whole and the
collector's write barrier 9%.

## The binary

Stripped, bytes, the probes of `internal/bench/probe`:

```
                                          v0.8.1      v0.9.1
a program that reads the file          1,597,600   1,597,600
and decodes it by toml                 1,781,920   1,794,208
and builds a Config of it              2,568,352   2,379,936
config over toml                         786,432     585,728
config over toml, in a program that
links net, flag, regexp and context      561,152     372,736
```

What the 586 KB are: 213 KB is `net`, `flag` and `context`, which the last row's
program links anyway and config's exported names bind it to ([to do](todo.md)).
Of the rest, by the symbols the linker keeps: config's own code (the typed paths
that make a read allocate nothing; 8 KB for the marks, which a struct's tags
reach; 24 KB for a refusal's element and line, toml's line finder with it, which
lexes a document's bytes only when an error is built and needs none of toml's
Document), and what config reaches of `time`, `runtime`, `slices`, `reflect`
and the linker's type data. SHA-256 and
the packages under it (152 KB) and `net/url` (20 KB) are no longer linked;
discovery, a flag set's code and the template's (78 KB with what only they
reached) and an upgrade's options are linked only by a program that uses them.

## Before main

```
                                  v0.8.1              v0.9.1
packages initialized                  38                  25      (toml's probe: 15)
allocations, bytes          110   10,584 B       74   8,008 B     (toml's probe: 23, 4,952 B)
config's own                 20    1,136 B        0       0 B
a start, exec to exit,
config's probe over toml's       0.64 ms             0.15 ms
```

What is left initializes for `net` (its own, `net/netip`, `internal/godebug` and
a DNS table: 46 allocations), `flag` (2) and `context` (1). `regexp`, which the
`Pattern` validator imports, initializes without allocating.

## A store's system calls

```
                     v0.8.1   v0.9.1
LoadFile, LoadStore       9        7    a sized read and one for its end, where four were made
FileStore.Store          34       31
Persist, Save            64       56
```

A store call asks the system who it runs as once: v0.8.1 asked at every check
of an owner, once a name on the path for root and twice for another user (4
times a `Store` and 8 a `Persist` here, 20 and 40 as another user on a path
nine names deep). The lock, the pinned directory, the temporary file, the two
syncs and the rename are the rest.

## The watcher at rest

A minute of the default one-second poll over an untouched 1 KB file, beside a
process that does nothing:

```
                        CPU     wake-ups   bytes read   calls to read
v0.8.1              13.5 ms        267        61,255         294
v0.9.1, by content  12.7 ms        268        61,284         182
v0.9.1, by stat      6.0 ms        191         3,259          47
idle                 0.1 ms          4            97           3
```

A poll by content (`CheckContent`) is a stat, an open, two fstats, a read of the
whole file and one for its end, a close and a fingerprint of the bytes: 5.7 us
and 16 allocations (v0.8.1: 8.0 us and 22). A poll by stat (`CheckStat`, the
default) of a file at rest is the stat alone: 0.7 us and the two allocations
`os.Stat` makes. The watcher reads a file it has not yet seen stand for two
seconds, which is the 3 KB above: three reads after its start. What is left of
the CPU is the sixty wake-ups themselves, which only the system's change
notifications would spare ([to do](todo.md)); what a poll by stat no longer sees
is in [live reconfiguration](reconfiguration.md).

## Each cut and the rows it moved

One commit a cut, in order, up to the last of them: what the release adds after
(the marks, a refusal's place, the upgrade options, the watcher's check) is in
the sections above. Of twenty rows, those a cut moved by more than 7% in time or
5% in allocations: time, bytes and allocations before, then after. Medians of
three rounds rotated among the commits on one pinned core. `binary` is config's
probe over toml's, stripped.

```
file: a document's fingerprint keyed in process, no crypto linked
  binary over toml 786,432 -> 634,880 bytes
  before main 38 -> 25 packages, 109 -> 94 allocations
  Poll                      7.9 us       3,556       22  ->    7.1 us       3,460       21

config: a path's source values behind one pointer, no map each
  binary over toml 634,880 -> 638,976 bytes
  Build/terminal/none       173 us      60,968      610  ->    167 us      57,128      530
  Build/terminal/file       312 us     106,392    1,466  ->    295 us      94,264    1,386
  Build/terminal/env        223 us      90,192      953  ->    217 us      85,008      873
  Build/paths=1000/none    27.7 ms   1,979,779   13,559  ->   28.2 ms   1,883,779   11,559
  Take                      314 us     119,545    1,818  ->    297 us     105,641    1,701
  Set                       6.0 us       6,488       20  ->    5.5 us       6,216       19
  LoadFile/1KB              135 us      57,296      927  ->    126 us      47,232      890
  Rest/terminal                         25,057  ->                14,849   bytes a Config at rest

file: a load names, reads and copies only what it keeps
  binary over toml 638,976 -> 647,168 bytes
  before main 94 -> 84 allocations
  system calls of a load 9 -> 7, of a Persist 64 -> 62
  Build/terminal/file       295 us      94,264    1,386  ->    264 us      85,600    1,179
  Take                      297 us     105,641    1,701  ->    267 us      97,225    1,499
  LoadUpgraded             1.06 ms     380,769    6,601  ->    817 us     302,071    4,920
  LoadFile/1KB              126 us      47,232      890  ->  100.0 us      37,544      682
  LoadFile/1MiB            50.6 ms  20,254,606  408,464  ->   35.3 ms  12,534,840  306,418
  Document/Upgrade          851 us     399,984    6,089  ->    772 us     383,856    5,505
  Document/UpgradeClean     449 us     199,160    3,192  ->    289 us     144,440    2,093
  Document/Persist          244 us     117,088    1,682  ->    188 us     102,536    1,303
  Poll                      7.2 us       3,460       21  ->    5.8 us       2,252       16

value: a scalar is its own copy, plain containers copied directly
  binary over toml 647,168 -> 671,744 bytes
  Build/terminal/none       166 us      57,128      530  ->    160 us      55,920      427
  Build/terminal/file       264 us      85,600    1,179  ->    242 us      81,000      830
  Build/terminal/env        216 us      85,008      873  ->    207 us      83,416      745
  Build/paths=1000/none    27.8 ms   1,883,778   11,559  ->   27.1 ms   1,854,978    9,059
  Take                      267 us      97,225    1,499  ->    235 us      87,976      834
  LoadUpgraded              817 us     302,071    4,920  ->    711 us     280,453    3,393
  Read/Get/int               91 ns          16        2  ->     29 ns           0        0
  Read/Get/list             1.8 us         584       28  ->    261 ns         152        2
  Read/GetTyped/int         285 ns          40        5  ->    217 ns          24        3
  Read/AsStruct            13.9 us       3,560      109  ->    3.6 us       1,464       12
  Set                       5.7 us       6,216       19  ->    5.4 us       6,192       16
  LoadFile/1KB            100.0 us      37,544      682  ->   83.6 us      34,120      434
  LoadFile/1MiB            35.3 ms  12,534,840  306,418  ->   22.3 ms   9,273,803  102,570
  Document/Upgrade          772 us     383,856    5,505  ->    701 us     368,768    4,443
  Document/UpgradeClean     289 us     144,440    2,093  ->    259 us     137,576    1,597
  Document/Persist          188 us     102,536    1,303  ->    172 us      99,064    1,049
  Document/Save             897 us     188,433    3,083  ->    911 us     185,340    2,840
  Rest/terminal                         14,865  ->                14,609   bytes a Config at rest

register: paths registered in line with their number, not its square
  binary over toml 671,744 -> 667,648 bytes
  Build/terminal/none       160 us      55,920      427  ->   46.1 us      19,800      256
  Build/terminal/file       242 us      81,000      830  ->    123 us      43,024      579
  Build/terminal/env        207 us      83,416      745  ->   90.5 us      47,144      564
  Build/paths=1000/none    27.1 ms   1,854,978    9,059  ->   1.14 ms     616,604    6,075
  Take                      235 us      87,976      834  ->    108 us      47,296      579
  LoadUpgraded              711 us     280,453    3,393  ->    540 us     223,849    2,677
  Set                       5.4 us       6,192       16  ->    2.3 us       5,864        7
  LoadFile/1KB             83.6 us      34,120      434  ->   75.5 us      29,544      350
  LoadFile/1MiB            22.3 ms   9,273,803  102,570  ->   20.6 ms   7,957,519  102,422
  Document/Upgrade          701 us     368,768    4,443  ->    691 us     353,640    4,089
  Document/UpgradeClean     259 us     137,576    1,597  ->    250 us     130,464    1,429
  Document/Persist          172 us      99,064    1,049  ->    162 us      93,432      946
  Document/Save             911 us     185,340    2,840  ->    862 us     179,897    2,593

loader: no environment read where none can be, arguments unsorted
  binary over toml 667,648 -> 671,744 bytes
  Build/terminal/none      46.1 us      19,800      256  ->   44.7 us      16,928      232
  Build/terminal/file       123 us      43,024      579  ->    111 us      36,856      543
  Build/terminal/env       90.5 us      47,144      564  ->   63.5 us      23,168      306
  Build/paths=1000/none    1.14 ms     616,604    6,075  ->   1.06 ms     534,073    6,049
  LoadFile/1KB             75.5 us      29,544      350  ->   69.2 us      26,264      338

decode: a scalar read allocates nothing, a Scan builds no tree
  binary over toml 671,744 -> 659,456 bytes
  Build/terminal/none      44.7 us      16,928      232  ->   27.2 us      10,665      136
  Build/terminal/file       111 us      36,856      543  ->   90.9 us      30,841      440
  Build/terminal/env       63.5 us      23,168      306  ->   45.6 us      16,880      208
  Build/paths=1000/none    1.06 ms     534,073    6,049  ->    602 us     302,543    3,328
  Take                      101 us      44,016      567  ->   91.5 us      39,096      463
  LoadUpgraded              524 us     214,401    2,629  ->    448 us     195,867    2,134
  Read/GetTyped/int         220 ns          24        3  ->     44 ns           0        0
  Read/Scan                22.8 us       7,208       99  ->    6.3 us       1,480       14
  LoadFile/1KB             69.2 us      26,264      338  ->   65.8 us      25,968      320
  LoadFile/1MiB            20.8 ms   7,954,231  102,410  ->   19.7 ms   7,302,419   61,672

error: kinds that are another's too laid out, none made at init
  binary over toml 659,456 -> 655,360 bytes
  before main 84 -> 76 allocations

config: values set where written, a load's tree kept as it is
  binary over toml 655,360 -> 577,536 bytes
  Build/terminal/none      26.9 us      10,665      136  ->   18.3 us      10,088      129
  Build/terminal/file      90.0 us      30,841      440  ->   69.0 us      24,553      347
  Build/terminal/env       45.3 us      16,880      208  ->   36.1 us      16,152      193
  Build/paths=1000/none     594 us     302,543    3,328  ->    408 us     284,540    3,128
  Take                     90.0 us      39,096      463  ->   69.6 us      32,544      366
  LoadUpgraded              447 us     195,867    2,134  ->    376 us     167,113    1,779
  LoadFile/1KB             65.9 us      25,968      320  ->   54.3 us      21,856      233
  LoadFile/1MiB            19.4 ms   7,302,422   61,672  ->   17.9 ms   5,986,593   61,521
  Document/Upgrade          649 us     342,144    4,003  ->    621 us     328,776    3,754
  Document/UpgradeClean     235 us     126,592    1,381  ->    223 us     120,800    1,249
  Document/Persist          152 us      89,840      915  ->    139 us      86,504      833
  Rest/terminal                         14,657  ->                14,369   bytes a Config at rest

file: an upgrade the template can add nothing to skips the fill
  LoadUpgraded              376 us     167,113    1,779  ->    235 us      97,989      938
  Document/UpgradeClean     223 us     120,800    1,249  ->   81.7 us      49,184      400

watch: a reload error's line ends by a loop, nothing made at init
  before main 76 -> 74 allocations

deps: toml v0.14.0, Save checks comments without formatting
  binary over toml 577,536 -> 573,440 bytes
  Build/terminal/file      69.5 us      24,617      347  ->   61.3 us      24,617      257
  Take                     70.3 us      32,640      366  ->   61.2 us      32,640      276
  LoadUpgraded              236 us      97,989      938  ->    199 us      83,287      591
  LoadFile/1KB             54.4 us      21,888      233  ->   46.3 us      21,880      143
  LoadFile/1MiB            18.1 ms   5,986,624   61,521  ->   14.7 ms   5,967,380   21,907
  Document/Upgrade          631 us     329,988    3,760  ->    337 us     195,882    1,203
  Document/UpgradeClean    81.8 us      49,184      400  ->   53.8 us      34,480      143
  Document/Persist          141 us      86,568      833  ->   82.9 us      56,328      289
  Document/Save             884 us     178,568    2,546  ->    598 us      63,912      554

value: a URL told by name, read by its methods: no net/url linked
  binary over toml 573,440 -> 552,960 bytes
```

## Two programs

Read-only checks of two programs that take their settings through config,
built on v0.8.1 and on v0.9.1, medians of 400 starts:

```
                                                   before config    v0.8.1    v0.9.1
a nested terminal, exec to first frame, 14 keys         3.74 ms    4.22 ms   3.88 ms
  a file of every key                                   4.19 ms    4.80 ms   4.22 ms
  its settings read alone, 14 keys                       124 us     365 us    144 us
  its stripped binary, bytes                          5,161,120  5,996,704  5,890,208
a file manager, exec to exit, a check of its file                  14.45 ms  12.77 ms
  a file refused at the end of the read                             6.78 ms   5.66 ms
  its stripped binary, bytes                                     27,054,240 27,160,736
```

The second program links SHA-256, `net/url` and toml's Document whatever config
imports, so it gains no bytes and carries config's larger typed paths. Both
pin refusal texts in tests of their own, which a refusal's line now moves.
