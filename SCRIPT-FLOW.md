# Поток выполнения `mikrotik-routing`

Схемы собраны по коду утилиты: Rust-часть (`src/`: разбор `.env` и `routing.yml`, REST-транспорт,
режимы) и встроенные шаблоны RouterOS-скриптов (`assets/rsc/*.rsc`), в которые при заливке
подставляются ресурсы из `routing.yml` и параметры `.env`. Реализация одна — **Rust + Tokio**.

* Источник истины по поведению, параметрам и диагностике — [README.md](README.md); этот файл только
  визуализирует поток. При правке кода или текстов `.rsc` схемы обновляются **вручную**.
* Диаграммы — [Mermaid](https://mermaid.js.org/): рисуются на GitHub/GitLab и в VS Code
  (Markdown Preview Mermaid Support). Ничего дополнительно генерировать не нужно.
* Обозначения: `([ ... ])` — вход/выход режима, `{ ... }` — развилка, `[ ... ]` — действие.
  «Роутер» в тексте — MikroTik 192.168.88.1, «RPi» — RaspberryPi 192.168.88.186 (шлюз туннеля).

## Содержание

- [Крупными мазками](#крупными-мазками)
- [1. Старт: .env, параметры, встроенные скрипты, выбор режима](#1-старт-env-параметры-встроенные-скрипты-выбор-режима)
- [2. `--setup`: полный цикл](#2---setup-полный-цикл)
- [3. `--update`: обновление списков](#3---update-обновление-списков)
- [4. `vpn-setup` — конфигурация на роутере](#4-vpn-setup--конфигурация-на-роутере)
- [5. `vpn-ips-update` — стадия 1](#5-vpn-ips-update--стадия-1-стейджинг)
- [6. `vpn-ips-apply` — стадия 2](#6-vpn-ips-apply--стадия-2-применение)
- [7. `vpn-dst-build` — стадия 3](#7-vpn-dst-build--стадия-3-объединяющий-список)
- [8. `vpn-host-sync` — добор wildcard-имён](#8-vpn-host-sync--добор-wildcard-имён)
- [9. `--test`: приёмочные тесты](#9---test-приёмочные-тесты)
- [10. `--cleanup`: снос конфигурации](#10---cleanup-снос-конфигурации)
- [11. Последовательность REST-вызовов при `--setup`](#11-последовательность-rest-вызовов-при---setup)
- [12. Карта кода](#12-карта-кода)
- [13. Что важно помнить о потоке](#13-что-важно-помнить-о-потоке)

---

## Крупными мазками

```mermaid
flowchart LR
    ENV[".env"] --> MAIN["mikrotik-routing: разбор аргумента"]
    MAIN -->|"--setup"| S["main_setup"]
    MAIN -->|"--update"| U["main_update"]
    MAIN -->|"--verify"| V["main_verify"]
    MAIN -->|"--test"| T["main_test"]
    MAIN -->|"--cleanup"| K["main_cleanup"]
    S --> MIK["роутер: vpn-setup<br/>+ обновление списков"]
    U --> MIK
    V --> RPT["только чтение: отчёт о состоянии"]
    T --> CURL["10 curl-проверок с этой машины"]
    K --> DEL["удаление всех своих объектов"]
```

Три вещи, которые объясняют всю остальную структуру скрипта:

1. **Сеть к роутеру — только REST** (`GET/PUT/PATCH/POST/DELETE` на `http://192.168.88.1/rest/...`),
   ssh не нужен. Ошибки RouterOS-скрипта приходят **в теле HTTP-ответа**, а не в `/log` роутера.
2. **Логика на роутере, а не в бинаре.** Бинарь заливает пять RouterOS-скриптов и запускает их; всё,
   меняет конфигурацию, делает `vpn-setup`, всё, что наполняет списки, — `vpn-ips-update` +
   `vpn-ips-apply` + `vpn-dst-build` (+ `vpn-host-sync`).
3. **Один REST-запуск ≤ 60 с.** Роутер через минуту отвечает `Session closed` и убивает скрипт,
   поэтому обновление списков разделено на три стадии, а у планировщика (без REST-сессии) лимита нет.

---

## 1. Старт: .env, параметры, встроенные скрипты, выбор режима

Всё, что ниже, выполняется при любом запуске — до выбора режима.

```mermaid
flowchart TD
    A(["mikrotik-routing ARG"]) --> B["DIR = каталог бинаря<br/>ENV_FILE = значение ENV_FILE или DIR/.env"]
    B --> C{"файл .env существует"}
    C -->|"да"| D["копия без CR в mktemp,<br/>set -a, source, set +a<br/>ENV_FOUND=yes"]
    C -->|"нет"| E["ENV_FOUND=no,<br/>работают значения по умолчанию"]
    D --> F["параметры стенда из .env:<br/>MIKROTIK, MT_USER, MT_PASS, LAN_SUBNET, TUNNEL_GW,<br/>TABLE, DST_LIST, STAGE_LIST, SCHED_TIME, SYNC_INTERVAL"]
    E --> F
    F --> G["фиксированные имена объектов:<br/>vpn-setup, vpn-ips-update, vpn-ips-apply, vpn-dst-build,<br/>vpn-host-sync, vpn-cleanup, TAG = vpn-tunnel:"]
    G --> H["REST = http://MIKROTIK/rest<br/>WORK = mktemp -d, trap rm -rf на EXIT"]
    H --> I["heredoc: пять текстов RouterOS-скриптов в WORK<br/>vpn-setup.rsc, vpn-ips-update.rsc, vpn-ips-apply.rsc,<br/>vpn-dst-build.rsc, vpn-host-sync.rsc"]
    I --> J["sync_params: sed подставляет параметры .env<br/>в тексты .rsc — дублировать их в .rsc не нужно"]
    J --> K{"ARG — первый аргумент, по умолчанию --setup"}
    K -->|"--setup, --all, пусто"| M1["main_setup"]
    K -->|"--update, --update-only"| M2["main_update"]
    K -->|"--verify"| M3["main_verify"]
    K -->|"--test"| M4["main_test"]
    K -->|"--cleanup"| M5["main_cleanup"]
    K -->|"--print-rsc"| M6["print_rsc: печать пяти текстов,<br/>роутер не затрагивается"]
    K -->|"-h, --help, help"| M7["usage: блок Usage из шапки файла"]
    K -->|"иное"| M8["c_err unknown option, usage, exit 2"]
```

Что стоит держать в голове про этот блок:

* `.env` читается **через копию без `\r`** — иначе Windows-редактор с CRLF ломает REST-логин.
  Значений по умолчанию для `MT_USER`/`MT_PASS` нет: все режимы, кроме `--print-rsc` и `--help`,
  начинаются с `require_credentials` и при пустых логине/пароле выходят с кодом **2**.
* `sync_params` правит тексты `.rsc` после heredoc-ов: `LAN`, `GW`, `TBL`, `DST`, `STAGE`,
  подстроки `vpn-dst` / `vpn-stage`, `routing-table="vpn"` / `name="vpn"`, `start-time=...`,
  `interval=5m`. Поэтому параметр меняется в `.env`, а имена объектов — никогда.
* Файлы в `WORK` (временный каталог) живут до выхода: `trap` удаляет их на `EXIT`.

---

## 2. `--setup`: полный цикл

```mermaid
flowchart TD
    A(["main_setup"]) --> B["preflight: hdr + show_env<br/>какой .env и какие параметры в работе"]
    B --> C["GET /system/resource"]
    C --> D{"REST отвечает"}
    D -->|"нет"| D1["c_err cannot talk to RouterOS REST API<br/>exit 1 — проверять MT_HOST/MT_USER/MT_PASS"]
    D -->|"да"| E["ping -c1 -W2 TUNNEL_GW<br/>молчит — только c_warn, работа продолжается"]
    E --> F["push_script x5:<br/>vpn-ips-update, vpn-ips-apply, vpn-dst-build,<br/>vpn-host-sync, vpn-setup"]
    F --> G{"script_id находит скрипт по имени"}
    G -->|"есть"| G1["PATCH /system/script/ID<br/>RouterOS script updated"]
    G -->|"нет"| G2["PUT /system/script<br/>RouterOS script created"]
    G1 --> H["run_script vpn-setup:<br/>POST /system/script/run и разбор тела ответа"]
    G2 --> H
    H --> I{"в ответе есть error"}
    I -->|"404 или script not found"| I1["sleep 2, повторный запуск по имени<br/>c_warn first start failed, retry succeeded"]
    I1 --> I2{"повтор прошёл"}
    I2 -->|"да"| L["main_update"]
    I2 -->|"нет"| I3["c_err, configuration NOT applied<br/>exit 1"]
    I -->|"прочая ошибка"| I3
    I -->|"нет"| L
    L --> M{"main_update вернул 0"}
    M -->|"нет"| M1["exit 1: конфигурация применена,<br/>но списки не обновлены"]
    M -->|"да"| N["show_objects: routing table, default-маршрут,<br/>правила по тегу, скрипты, планировщики, файлы"]
    N --> O["main_test: 10 curl-проверок"]
    O --> P(["exit = число проваленных проверок"])
```

Детали, которые видны только в коде:

* `vpn-setup` запускается **раньше** обновления списков: он создаёт пустые списки и правила,
  а `main_update` их наполняет. Если первая стадия обновления упадёт, списки останутся пустыми —
  именно об этом предупреждает сообщение `run --update again`.
* Повторный запуск после `404` безопасен: при `404` RouterOS-скрипт не выполнился ни на строку.
* `show_objects` и `main_test` вызываются из `case` (а не из `main_setup`), поэтому при ошибке
  конфигурации до отчёта и тестов дело не доходит.

---

## 3. `--update`: обновление списков

```mermaid
flowchart TD
    A(["main_update"]) --> B["push_script vpn-ips-update + run_script<br/>стадия 1: сбор в vpn-stage"]
    B --> C{"успех"}
    C -->|"нет"| C1["c_err IP lists NOT staged<br/>c_warn: если это был --setup, списки пусты,<br/>повторить --update — return 1"]
    C -->|"да"| D["push_script vpn-ips-apply + run_script<br/>стадия 2: пересборка списков сервисов<br/>и удаление записей удалённых списков"]
    D --> E{"успех"}
    E -->|"нет"| E1["c_err staged IP lists NOT applied — return 1"]
    E -->|"да"| D2["push_script vpn-dst-build + run_script<br/>стадия 3: пересборка объединяющего vpn-dst"]
    D2 --> E2{"успех"}
    E2 -->|"нет"| E3["c_err union list vpn-dst NOT rebuilt — return 1"]
    E2 -->|"да"| F["push_script vpn-host-sync + run_script<br/>добор wildcard-имён из кэша DNS"]
    F --> G{"успех"}
    G -->|"нет"| G1["c_warn wildcard hostnames NOT synced<br/>не фатально: списки уже обновлены"]
    G -->|"да"| G2["лог времени: stage 1/3, 2/3, 3/3"]
    G1 --> H["show_lists + show_log_tail"]
    G2 --> H
```

* Скрипты перезаливаются (`push_script`) перед каждым запуском — на роутере всегда та версия
  текста, что лежит в этом файле, даже если роутер отставал.
* Четыре REST-вызова — не оптимизация, а требование: 60-секундный лимит REST-сессии. Планировщик
  запускает три стадии одной строкой через `;` и в лимит не упирается.
* Стадия 4 (`vpn-host-sync`) здесь обычно не находит ничего: сразу после полного обновления
  wildcard-адреса уже в списках. Её настоящая работа — между ночными обновлениями.

---

## 4. `vpn-setup` — конфигурация на роутере

Первый RouterOS-скрипт: полностью идемпотентный. Каждый запуск начинается со снятия своих прошлых
объектов (всё помечено комментарием с тегом `vpn-tunnel:`) и легаси предыдущего подхода, а потом
создаёт конфигурацию заново. Списки адресов он только создаёт пустыми — наполняет их
`vpn-ips-update` / `vpn-ips-apply` / `vpn-dst-build`.

```mermaid
flowchart TD
    A(["vpn-setup на роутере"]) --> S1["1. легаси-маршруты: remove /ip route,<br/>где gateway = GW и routing-table = main"]
    S1 --> S2["2. очистка управляемых списков:<br/>LISTS из routing.yml (list всех сервисов<br/>+ vpn-dst + vpn-stage)"]
    S2 --> S3["2b. легаси: списки toVPN, toVPN-Telegram, vpn-test-list,<br/>scheduler и script update-vpn-ips, файлы update-vpn-ips,<br/>плюс все записи AUTO:* в списках, которых нет в routing.yml"]
    S3 --> S4["3. снять свои правила: mangle, raw, filter<br/>с комментарием vpn-tunnel:<br/>плюс правила по dst-address-list=vpn-test-list"]
    S4 --> S5["4. таблица маршрутизации: убрать маршруты из TBL,<br/>удалить TBL и создать заново add name=TBL fib<br/>при ошибке — add name=TBL без флага,<br/>занятую таблицу оставить с c_warn"]
    S5 --> S6["4b. /ip route add 0.0.0.0/0 gateway=GW routing-table=TBL<br/>comment = vpn-tunnel: default via RaspberryPi"]
    S6 --> S7["5. mangle prerouting mark-routing new-routing-mark=TBL<br/>src-address=LAN dst-address-list=DST passthrough=yes"]
    S7 --> S8["6. raw notrack: LAN -> DST<br/>comment = notrack outbound to RaspberryPi"]
    S8 --> S9["6b. raw notrack: DST -> LAN<br/>comment = notrack replies from RaspberryPi"]
    S9 --> S10["7. filter forward accept<br/>connection-state=established,related,untracked<br/>place-before первого правила forward"]
    S10 --> S11["8. scheduler vpn-ips-update:<br/>interval=1d, start-time=SCHED_TIME,<br/>on-event = run vpn-ips-update, run vpn-ips-apply,<br/>run vpn-dst-build"]
    S11 --> S12["9. scheduler vpn-host-sync:<br/>interval=SYNC_INTERVAL, on-event = run vpn-host-sync"]
    S12 --> S13(["log vpn-setup: done"])
```

Почему шаги выглядят именно так:

| Шаг | Причина именно такой реализации |
|-----|---------------------------------|
| 4 | В RouterOS 7.23 `fib` — **флаг**, `fib=yes` даёт `expected end of command`. Таблица пересоздаётся, чтобы у оставшейся от прошлых проб таблицы флаг точно был выставлен. |
| 5–6 | Маркировка + отдельная таблица вместо 172 статических маршрутов в `main`: у `/routing rule` в 7.23 нет `dst-address-list`. |
| 6, 6b | Путь асимметричный (RPi отвечает клиентам напрямую), без `notrack` в обе стороны `forward drop invalid` режет ACK-и клиентов; fasttrack к notrack-трафику не применяется. |
| 7 | `untracked`-соединения должны проходить `forward`, правило ставится первым; если `place-before` не удался — правило добавляется в конец и пишется `c_warn`. |
| 8, 9 | Планировщик запускает **три** стадии обновления; лимита 60 с у него нет. |

---

## 5. `vpn-ips-update` — стадия 1 (стейджинг)

Наполняет только служебный список `vpn-stage`. Ни один боевой список здесь не трогается: упавшая
загрузка не может обнулить рабочие списки.

```mermaid
flowchart TD
    A(["vpn-ips-update: стадия 1"]) --> B["vpn-stage очищается полностью"]
    B --> C["foreach SRCS из routing.yml:<br/>строка = имя списка + url"]
    C --> C1["/tool fetch в файл vpn-dl.txt,<br/>mode=https, check-certificate=no, пауза 1s"]
    C1 --> C2{"fetch ok"}
    C2 -->|"нет"| C3["FAIL = FAIL + 1"]
    C2 -->|"да"| C4["разбор построчно: пустые строки, строки с символом<br/>комментария и строки с двоеточием — пропуск"]
    C4 --> C5["add vpn-stage address=префикс comment=имя списка,<br/>затем /file remove и лог staged N prefixes"]
    C3 --> C6{"остались источники"}
    C5 --> C6
    C6 -->|"да"| C1
    C6 -->|"нет"| D["foreach HOSTS: 19 записей,<br/>строка = имя списка + имя хоста"]
    D --> D1{"имя начинается с шаблона звезда-точка"}
    D1 -->|"да"| D2["пропуск: шаблон резолвить нельзя,<br/>адреса придут из кэша DNS"]
    D1 -->|"нет"| D3["/ip dns resolve, до 3 попыток с паузой 2s"]
    D3 --> D4{"получилось"}
    D4 -->|"нет"| D5["FAIL = FAIL + 1, log warning cannot resolve"]
    D4 -->|"да"| D6["add vpn-stage address=IP/32 comment=имя списка"]
    D2 --> E["скан /ip dns cache where type=A<br/>(один проход: словарь NAMES, словарь ALIAS по CNAME, суффиксы зон)"]
    D5 --> E
    D6 --> E
    E --> E1["имя из кэша ТОЧНО равно имени из hosts / CNAME-цели<br/>(до двух переходов) / заканчивается на .зона<br/>сравнение хвоста через :pick"]
    E1 --> E2["совпало — add vpn-stage address=data/32 comment=имя списка<br/>дубликаты молча пропускаются"]
    E2 --> F{"у списка были сбои загрузки/резолва"}
    F -->|"да"| F1["удалить его записи из vpn-stage (list is incomplete):<br/>живой список остаётся нетронутым"]
    F -->|"нет"| F2["list staged completely"]
    F1 --> G(["log: staged N entries, failed sources/hosts: FAIL<br/>применение — задача vpn-ips-apply"])
    F2 --> G
```

* Почему `:resolve` мало: он отдаёт только **первую** A-запись, а у Cloudflare-имён их две и порядок
  меняется. Проход по кэшу DNS добирает все адреса, включая CNAME-цель (`<хост>.cdn.cloudflare.net`
  у Cloudflare, `<хост>.edgekey.net` → `e*.akamaiedge.net` у Akamai).
* Почему проход по кэшу нужен ещё и для wildcard-зон: имя попадает в кэш только после запроса
  клиента. Пока клиент LAN не спросил имя зоны, адресов у такой записи нет — это нормальное состояние.
* Фильтр `where name=...` в меню `/ip dns cache` молча игнорируется, поэтому сравнение имён делается
  вручную. «По вхождению» больше не сравнивается: такое правило затягивало чужие домены (запись
  `t.co` ловила `avatars.githubusercontent.com` и `quizlet.com`), и удалённый из `routing.yml` хост
  продолжал ходить через туннель. Сопоставление идёт по словарям имён и CNAME-целей, а зоны — по
  хвосту через `:pick`.

---

## 6. `vpn-ips-apply` — стадия 2 (применение)

Пересобирает списки сервисов из `vpn-stage` и убирает записи списков, которых в `routing.yml` больше
нет. Заменяются **только свои** записи (комментарий `AUTO:<list>`), поэтому адреса, добавленные
руками, переживают обновление.

```mermaid
flowchart TD
    A(["vpn-ips-apply: стадия 2"]) --> B["staged = все записи vpn-stage"]
    B --> C{"staged пуст"}
    C -->|"да"| C1["log error nothing staged,<br/>боевые списки остаются как были"]
    C -->|"нет"| D["foreach списков сервисов из routing.yml"]
    D --> D1["new = записи vpn-stage с comment = этот список"]
    D1 --> D2{"new не пуст"}
    D2 -->|"нет"| D3["список не меняется (list kept):<br/>стейджинг этого списка неполный<br/>или список убран из конфигурации"]
    D2 -->|"да"| D4["удалить свои старые записи этого списка<br/>с комментарием AUTO:&lt;list&gt;"]
    D4 --> D5["перенести new с comment=AUTO:&lt;list&gt;,<br/>конфликт с ручной записью = duplicate skipped"]
    D3 --> E["дешёвая проверка сирот: число AUTO-записей<br/>больше суммы известных? → проход по AUTO-записям,<br/>удаление тех, чей список не в routing.yml"]
    D5 --> E
    E --> F["удалить все записи vpn-stage"]
    F --> G(["log vpn-ips-apply: done"])
```

* Порядок важен: сначала удаляются свои старые записи, потом добавляются новые. Ручная запись с тем же
  адресом остаётся, а `add` из стейджинга молча падает в `on-error` и увеличивает счётчик `duplicate`.
* Если источник или резолв упал, стадия 1 **выбрасывает** стейджинг этого списка — здесь у него нет
  записей, и список остаётся нетронутым (защита от сокращения при сетевом сбое). Именно поэтому
  `--setup`, который предварительно очистил списки, требует повторного `--update` после сбоя.
* Записи `AUTO:*` в списках, которых нет в `routing.yml` (удалили сервис или переименовали `list`),
  удаляются: проверка «сколько всего AUTO-записей» дешёвая, а полный проход с чтением `list` каждой
  записи (~15 с на этом роутере) выполняется только когда счётчики разошлись.
* `vpn-stage` очищается в конце — стадия 2 применяет ровно то, что было собрано одной стадией 1.
* Объединяющий `vpn-dst` здесь **не** трогается: это работа стадии 3.

---

## 7. `vpn-dst-build` — стадия 3 (объединяющий список)

Строит `vpn-dst` — список, который читают правило mangle и правила `raw notrack` — только из списков
сервисов. Адрес, который перестал выводиться из `routing.yml`, не попадает в списки сервисов, поэтому
не может остаться и здесь. Ручные записи в `vpn-dst` (комментарий не `AUTO:*`) не трогаются.

```mermaid
flowchart TD
    A(["vpn-dst-build: стадия 3"]) --> B["удалить свои AUTO-записи из vpn-dst"]
    B --> C["foreach списков сервисов из routing.yml"]
    C --> D["взять записи с comment=AUTO:&lt;list&gt;<br/>и добавить их адреса в vpn-dst как AUTO:vpn-dst"]
    D --> E(["log: vpn-dst = N entries (столько-то добавлено,<br/>столько-то duplicate(s) skipped)"])
```

* Почему отдельный скрипт: пересборка шести списков и объединяющего списка вместе не укладывается в
  60 с REST-лимита (проверено на стенде — первая версия «apply + dst» упиралась в `Session closed`).
* Раньше `vpn-dst` собирался из `vpn-stage`; теперь источник — живые списки сервисов. Это значит, что
  список, который остался на прежнем содержимом из-за сбоя, всё равно целиком попадает в `vpn-dst`.

---

## 8. `vpn-host-sync` — добор wildcard-имён

Четвёртая стадия, работает **между** ночными обновлениями (`SYNC_INTERVAL`, по умолчанию 5 минут).
Только добавляет адреса: чистка устаревших остаётся за `vpn-ips-apply`.

```mermaid
flowchart TD
    A(["vpn-host-sync: запуск по планировщику"]) --> B["WILD: wildcard-зоны из routing.yml<br/>(пара list + *.zone)"]
    B --> C["foreach wildcard: zone = шаблон без ведущей звёздочки"]
    C --> D["foreach /ip dns cache where type=A"]
    D --> E{"имя из кэша заканчивается на zone"}
    E -->|"нет"| F["пропуск"]
    E -->|"да"| G["проверка дубликата: адрес без маски и адрес с /32 —<br/>RouterOS хранит запись /32 без маски"]
    G --> H{"уже есть в списке"}
    H -->|"да"| F
    H -->|"нет"| I["add в список из WILD и в DST<br/>comment=AUTO:имя списка"]
    I --> J(["молчит, если добавлять нечего<br/>иначе log: N address(es) added"])
```

* Отличие от прохода по кэшу в `vpn-ips-update`: здесь читаются только wildcard-записи, и запись
  ищется по **суффиксу** зоны, а не по вхождению всего имени хоста.
* `WILD` заполняется из `routing.yml` (`services[].wildcards`) — отдельно дублировать зону в скрипте
  не нужно.

---

## 9. `--test`: приёмочные тесты

Проверяются не только коды ответов, но и то, что трафик реально ушёл в туннель: remote IP каждого
ответа обязан попадать в `vpn-dst`. Подробная таблица тестов — в
[README, раздел «Приёмочные тесты»](README.md#приёмочные-тесты).

```mermaid
flowchart TD
    A(["main_test"]) --> B["load_dst: GET address-list DST_LIST,<br/>снимок vpn-dst в WORK/vpn-dst.txt"]
    B --> C["печать числа записей в vpn-dst"]
    C --> D["11 x run_test: имя, URL, маркер в теле,<br/>минимальный размер, допустимые HTTP-коды"]
    D --> E["curl --max-time 40, Connection: close, User-Agent браузера<br/>метрики: http_code, size_download, remote_ip"]
    E --> F["проверки: код в допуске, размер не меньше минимума,<br/>маркер найден в теле, remote IP покрыт vpn-dst"]
    F --> G{"все четыре проверки прошли"}
    G -->|"да"| G1(["PASS"])
    G -->|"нет"| G2(["FAIL и причины в скобках:<br/>http-КОД, size меньше минимума, marker, not-tunnelled"])
    G1 --> H{"сколько провалов всего"}
    G2 --> H
    H -->|"0"| I(["all acceptance tests PASSED, exit 0"])
    H -->|"N"| J(["N acceptance test(s) FAILED, exit = N"])
```

Почему в тестах встречаются «странные» URL и коды:

| Тест | Особенность |
|------|-------------|
| `linkedin` | корень `www.linkedin.com` отдаёт curl'у Cloudflare-challenge (`403`, `Just a moment...`), поэтому проверяется `/legal/user-agreement` (`200`, ~180 КБ) |
| `cardinal` | за Cloudflare, на простой GET отвечает `403` — допустимы оба кода, важна маршрутизация |
| `modirum` | корень ACS сбрасывает простой GET в `000`, поэтому берётся `/robots.txt` (`200`, `User-agent`) |
| `guitarpro` | CDN-хосты отдают на корень `404`, поэтому берётся `/robots.txt` у `assets-wp` (все имена зоны — за одной парой anycast-адресов) |
| `x` | прямой доступ к `x.com` с этой машины не проходит (`000`), поэтому проверяется `/robots.txt` (`200`, `User-agent`); через туннель remote IP `172.66.0.227` попадает в `vpn-dst` |

Тесты имеют смысл только с рабочей машины (192.168.88.28): её шлюз по умолчанию — MikroTik.

---

## 10. `--cleanup`: снос конфигурации

Меняет боевое состояние: удаляет всё, что создал скрипт. Текст сноса тоже генерируется на месте
(heredoc + `sync_params`), поэтому переопределения `.env` (имя таблицы, списки) соблюдаются.

```mermaid
flowchart TD
    A(["main_cleanup"]) --> B["heredoc: vpn-cleanup.rsc<br/>+ sync_params на него"]
    B --> C["push_script vpn-cleanup + run_script"]
    C --> C1["удалить правила mangle, raw, filter<br/>с комментарием vpn-tunnel:"]
    C1 --> C2["удалить списки vpn-* и легаси:<br/>toVPN, toVPN-Telegram, vpn-test-list, p2-stage, p3-list, p3rest,<br/>плюс все записи AUTO:* (списки, которых уже нет в routing.yml)"]
    C2 --> C3["удалить маршруты и таблицу TBL"]
    C3 --> C4["удалить планировщики vpn-ips-update и vpn-host-sync"]
    C4 --> C5["удалить файлы vpn-*"]
    C5 --> D["DELETE /system/script/ID для vpn-ips-update, vpn-ips-apply,<br/>vpn-dst-build, vpn-host-sync, vpn-setup, vpn-cleanup"]
    D --> E(["show_objects: проверка, что объектов не осталось"])
```

После `--cleanup` LAN возвращается к обычной маршрутизации через WAN; восстановление — обычный
`--setup` (он заново создаст правила и наполнит списки).

---

## 11. Последовательность REST-вызовов при `--setup`

```mermaid
sequenceDiagram
    autonumber
    participant H as mikrotik-routing (WSL)
    participant M as MikroTik REST
    participant G as GitHub ipverse
    H->>M: GET /system/resource
    M-->>H: board-name, version, uptime
    H->>M: GET /system/script?name=N
    M-->>H: .id или пустой список
    H->>M: PATCH /system/script/id или PUT /system/script
    M-->>H: 200 OK
    H->>M: POST /system/script/run vpn-setup
    Note over H,M: соединение держится до конца скрипта,<br/>но не дольше 60 s
    M-->>H: тело ответа, при ошибке в нём поле error
    H->>M: POST /system/script/run vpn-ips-update
    M->>G: /tool fetch ipv4-aggregated.txt
    G-->>M: списки префиксов
    M->>M: vpn-stage, резолв имён, скан кэша DNS
    M-->>H: 200 OK, стадия 1 из 3
    H->>M: POST /system/script/run vpn-ips-apply
    M->>M: пересборка списков vpn-* и удаление AUTO-записей<br/>списков, которых нет в routing.yml
    M-->>H: 200 OK, стадия 2 из 3
    H->>M: POST /system/script/run vpn-dst-build
    M->>M: пересборка vpn-dst из списков сервисов
    M-->>H: 200 OK, стадия 3 из 3
    H->>M: POST /system/script/run vpn-host-sync
    M-->>H: 200 OK
    H->>M: GET address-list, GET /log
    M-->>H: размеры списков, хвост лога
```

Важно: ошибки RouterOS-скрипта при REST-запуске **не попадают в `/log` роутера** — они приходят
в теле ответа, поэтому `run_script` разбирает именно ответ и печатает
`RouterOS script '<name>' failed: {...}`.

---

## 12. Карта кода

| Где | Роль |
|-----|------|
| `src/ros.rs` (`get`/`send`/`delete`) | REST-транспорт: Basic auth, таймауты 30/120/60 с, тело ошибки сохраняется |
| `src/ros.rs` (`script_id`/`push_script`/`run_script`) | `.id` по имени, `PATCH`/`PUT` с CR-strip и компактным JSON, `POST /system/script/run` с повтором при `404` |
| `src/ros.rs` (`list`/`count`/`system_resource`) | разбор JSON (числа как в ответе), размеры списков, `/system/resource` |
| `src/rsc.rs` (`render`) | подстановка ресурсов из `routing.yml` (`LISTS`/`SRCS`/`HOSTS`/`WILD`/...) и параметров `.env` в шаблоны `assets/rsc/*.rsc` |
| `src/report.rs` (`show_env`/`objects`/`lists`/`log_tail`) | отчёт: окружение, таблица, маршрут, правила по тегу, скрипты, планировщики, файлы, размеры списков, лог |
| `src/modes/` (`setup`/`update`/`verify`/`test`/`cleanup`/`print_rsc`) | режимы работы |
| `src/modes/test.rs` (`load_dst`/`ip_in_dst`/`run_test`) | снимок `vpn-dst`, проверка «IP покрыт списком» (`src/net.rs`), одна приёмочная проверка |
| `src/modes/setup.rs` (`preflight`) | `show_env`, доступность REST, `ping` шлюза туннеля |
| `src/main.rs` (`run`/`run_with`/`dispatch`/`split_args`) | диспетчер режимов, `--dry-run`, коды возврата |

Побочные эффекты режимов:

| Режим | Меняет роутер | Что запускает |
|-------|---------------|---------------|
| `--setup`, `--all`, без аргумента | да | `vpn-setup`, затем `vpn-ips-update`, `vpn-ips-apply`, `vpn-dst-build`, `vpn-host-sync`, отчёт и тесты |
| `--update`, `--update-only` | только списки | `vpn-ips-update`, `vpn-ips-apply`, `vpn-dst-build`, `vpn-host-sync` |
| `--verify` | нет | только `GET`-запросы и печать состояния |
| `--test` | нет | 11 https-запросов с этой машины |
| `--cleanup` | да (удаляет всё своё) | `vpn-cleanup`, затем `DELETE` шести скриптов |
| `--print-rsc` | нет | ничего, печатает встроенные тексты |
| `--dry-run` | нет | печатает план REST-запросов (GET-ы при этом выполняются) |
| `-h`, `--help`, `help` | нет | печатает справку |

---

## 13. Что важно помнить о потоке

* **Ошибки обрабатываются явно** (в Rust — `Result` и `Error::Failed`, в RouterOS-скриптах —
  `on-error={}` и проверка тела ответа). Поэтому «тихий» отказ возможен только там, где он осознан
  (например, добавление уже существующей записи в список).
* **Порядок «сначала конфигурация, потом списки»**: `vpn-setup` очищает управляемые списки, поэтому
  сбой стадии 1 после `--setup` оставляет `vpn-dst` пустым до успешного `--update`.
* **Идемпотентность держится на теге** `vpn-tunnel:` для правил и на комментарии `AUTO:<list>` для
  записей списков. Всё, что помечено иначе, утилита не удаляет — это способ добавить свои правила
  и адреса, которые переживут и `--setup`, и `--cleanup`.
* **Режимы `--verify` и `--test` ничего не меняют** — ими безопасно проверять состояние.
  `--dry-run` тоже ничего не меняет: он только печатает план изменяющих запросов.
* **Схемы соответствуют текущей версии кода.** При изменении шагов (новый источник, новый режим,
  новый шаг в `vpn-setup`) обновлять и этот файл, и README.

