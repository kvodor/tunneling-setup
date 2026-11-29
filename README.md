# Туннельная маршрутизация YouTube / Instagram / LinkedIn / Telegram / X (x.com), Cardinal, Modirum и Guitar Pro через RaspberryPi → VPS

`mikrotik-routing` — утилита на Rust (Tokio), которая настраивает MikroTik так, чтобы трафик к заданным
ресурсам уходил **не напрямую в интернет**, а через RaspberryPi (192.168.88.186), который
завершает его в OpenConnect-туннель до VPS.

Настройка применяется с этой машины (Windows + WSL) по **RouterOS REST API** — ssh/sshpass не нужны.
Утилиту можно запускать повторно сколько угодно раз: она сама снимает свои прошлые объекты,
подтягивает свежие IP-списки с GitHub, включает ежедневное обновление по расписанию и проверяет
результат приёмочными тестами (11 https-запросов с этой машины).

---

## Содержание

- [Схема](#схема)
- [Как это работает на MikroTik](#как-это-работает-на-mikrotik)
- [Требования](#требования)
- [Настройка (.env)](#настройка-env)
- [Быстрый старт](#быстрый-старт)
- [Команды](#команды)
- [Что именно маршрутизируется](#что-именно-маршрутизируется)
- [Обновление IP-списков по расписанию](#обновление-ip-списков-по-расписанию)
- [Почему обновление состоит из трёх стадий](#почему-обновление-состоит-из-трёх-стадий)
- [Приёмочные тесты](#приёмочные-тесты)
- [Файлы проекта](#файлы-проекта)
- [Как добавить ресурс или свой IP](#как-добавить-ресурс-или-свой-ip)
- [Диагностика и грабли](#диагностика-и-грабли)
- [Полный снос конфигурации](#полный-снос-конфигурации)
- [Стенд и доступы](#стенд-и-доступы)
- [Приложение: требования, история, результаты](#приложение-требования-история-результаты)

---

## Схема

```
                          [ VPS 132.243.249.112 ]
                                     ^
                                     |  OpenConnect (tun0, 10.10.20.36/32)
                                     |
   [ Windows/WSL 192.168.88.28 ]     |     <- отсюда запускается mikrotik-routing и тесты
                 |
                 | LAN 192.168.88.0/24
                 |
     [ MikroTik 192.168.88.1 ] ------ ether1/WAN 172.30.201.30 ------> Internet
                 |                                                 (обычный трафик)
                 | LAN 192.168.88.0/24
                 |
     [ RaspberryPi 192.168.88.186 ] ---- tun0 ----> VPS
        шлюз туннеля: трафик из vpn-dst -> tun0 -> VPS
```

* Обычный трафик LAN идёт через MikroTik в интернет как обычно (WAN 172.30.201.30).
* Трафик к адресам из списка `vpn-dst` MikroTik заворачивает на RaspberryPi, оттуда — в tun0 до VPS.
* RaspberryPi отвечает клиентам **напрямую** (асимметричный путь), это учтено правилами `raw notrack`.

> Как всё это делает сама утилита (режимы, `vpn-setup`, стадии обновления списков, добор
> wildcard-имён, тесты, снос) — на диаграммах Mermaid: [SCRIPT-FLOW.md](SCRIPT-FLOW.md).

---

## Как это работает на MikroTik

Вся конфигурация создаётся RouterOS-скриптом `vpn-setup` (шаблон — `assets/rsc/vpn-setup.rsc`,
встроен в бинарь; списки и остальные ресурсы подставляются из `routing.yml` при заливке через
REST). Скрипт идемпотентен: при
каждом запуске он сначала снимает свои прошлые объекты (все помечены комментарием с префиксом
`vpn-tunnel:`) и легаси-конфигурацию предыдущего подхода (172 статических маршрута в main, списки
`toVPN` / `toVPN-Telegram`, скрипт и планировщик `update-vpn-ips`), а затем создаёт заново:

| № | Объект на роутере | Что делает |
|---|-------------------|------------|
| 1 | `/routing table add name=vpn fib` | отдельная таблица маршрутизации для туннельного трафика (флаг `fib` обязателен) |
| 2 | `/ip route add dst-address=0.0.0.0/0 gateway=192.168.88.186 routing-table=vpn` | синтетический default только для этой таблицы |
| 3 | mangle: `chain=prerouting action=mark-routing new-routing-mark=vpn src-address=192.168.88.0/24 dst-address-list=vpn-dst` | маркирует трафик LAN → vpn-dst |
| 4 | raw: `action=notrack` для LAN → vpn-dst | отключает conntrack (иначе ACK-и клиентов считаются invalid и `forward drop invalid` их режет) |
| 5 | raw: `action=notrack` для vpn-dst → LAN | то же для обратного направления (ответы RaspberryPi) |
| 6 | filter: `chain=forward action=accept connection-state=established,related,untracked` (ставится первым) | пропускает notrack-и соединения через forward |
| 7 | списки адресов `vpn-youtube`, `vpn-instagram`, `vpn-telegram`, `vpn-linkedin`, `vpn-x`, `vpn-extra` + объединяющий `vpn-dst` | то, что попадает в туннель |
| 8 | RouterOS-скрипты `vpn-ips-update` (стейджинг), `vpn-ips-apply` (пересборка списков сервисов), `vpn-dst-build` (пересборка `vpn-dst`) и `vpn-host-sync` (добор wildcard-имён) + планировщики `vpn-ips-update` (ежедневно 04:30) и `vpn-host-sync` (каждые 5 мин) | обновление списков: готовые IP-листы с GitHub + резолв имён на роутере + подхват имён из wildcard-зон |

Важные особенности реализации:

* **Маркировка + таблица, а не маршруты.** В RouterOS 7.23 у `/routing rule` нет `dst-address-list`,
  поэтому используется связка `mangle mark-routing` → `/routing table vpn` → default via RPi.
  В main-таблице маршрутов через 192.168.88.186 **нет вообще** (проверка `--verify` это показывает).
* **Префикс-тег `vpn-tunnel:`** — по нему `vpn-setup` и `vpn-cleanup` находят и снимают только свои
  правила; чужие (ручные) правила не трогаются.
* **`routing.yml` — единственный источник истины.** Списки собираются ровно по конфигурации: имя
  попадает в туннель только если оно (или зона-wildcard) там записано, а адрес — только если он
  пришёл из `sources` или из резолва этого имени. Каждый раз, когда стадия обновления для списка
  завершилась без ошибок, `vpn-ips-apply` **пересобирает список целиком**: адрес, который перестал
  выводиться из конфигурации, из туннеля уходит. Записи, оставшиеся от списка, которого в
  `routing.yml` больше нет (удалили сервис или переименовали `list`), удаляются, а объединяющий
  `vpn-dst` каждый раз собирается заново из списков сервисов. Итог: `--update` приводит роутер к
  конфигурации, а не дополняет прежнее состояние.
* **Записи в списках, созданные `vpn-ips-apply`, имеют комментарий `AUTO:<list>`** — при обновлении
  удаляются только они, руками добавленные адреса сохраняются.
* **Стейджинг.** Обновление сначала наполняет служебный список `vpn-stage`, и только потом данные
  переносятся в боевые списки. Если для списка не удалось ни скачать источник, ни резолвить имя,
  его стейджинг отбрасывается, и список остаётся нетронутым: неудачная загрузка (нет сети/DNS)
  никогда не обнуляет и не сокращает рабочие списки.
* **Политика скриптов на роутере:** `ftp,read,write,policy,test` (нужна для `/tool fetch` и правки
  address-list).

---

## Требования

* **Хост для запуска:** Windows (нативно или в WSL Ubuntu), из каталога проекта. Шлюз по
  умолчанию на этом хосте — MikroTik 192.168.88.1 (тесты идут с него, поэтому трафик реально
  заворачивается).
* **Сборка:** Rust 1.80+ с Tokio (асинхронный рантайм); внешних программ в рантайме нет —
  `curl` и `python3` не нужны, тексты RouterOS-скриптов (`assets/rsc/*.rsc`) встроены в бинарь.
  * Windows (PowerShell): `cargo build --release` → `target\release\mikrotik-routing.exe`;
  * Linux/WSL: `cargo build --release` → `target/release/mikrotik-routing`;
  * положите бинарь рядом с `routing.yml` и `.env` (в каталог проекта) — он ищет их «рядом с собой».
* **Файл `routing.yml` обязателен для всех режимов.** В нём заданы маршрутизируемые ресурсы
  (списки, источники, домены, wildcard-зоны) и приёмочные проверки; без него режимы завершаются
  ошибкой с подсказкой про `routing.example.yml`. Другой файл: `--config PATH` или `CONFIG_FILE`.
* **MikroTik:** RouterOS 7.23+ (проверено на 7.23.2 и 7.24.4, RB2011UiAS-2HnD, 192.168.88.1),
  включённый REST API (`http://192.168.88.1/rest`, сервис `www`).
* **Файл `.env` с доступами:** логин/пароль RouterOS и параметры стенда утилита берёт из `.env`
  рядом с бинарём (шаблон — `.env.example`), см. [Настройка (.env)](#настройка-env). В коде и в
  этом README секретов нет.
* **Туннель уже поднят:** на RaspberryPi работает `openconnect` до VPS, интерфейс `tun0`.
* Запуск — готовым бинарём рядом с `routing.yml` и `.env`: `./mikrotik-routing --verify` (WSL) или
  `.\mikrotik-routing.exe --verify` (PowerShell). Собирать и запускать из WSL удобно одной командой
  через `wsl.exe -e bash -c "cd /mnt/e/Code/setup-wg-tunnel && …"`.

---

## Настройка (.env)

Все доступы и параметры стенда хранятся в файле **`.env`** рядом с бинарём; в коде и в этом README
секретов нет. Создайте файл из шаблона:

```bash
wsl.exe -e bash -c "cd /mnt/e/Code/setup-wg-tunnel && cp .env.example .env"
```

| Переменная | По умолчанию | Назначение |
|------------|--------------|------------|
| `MT_HOST` | `192.168.88.1` | адрес RouterOS REST API |
| `MT_USER`, `MT_PASS` | — | логин и пароль роутера (**обязательны**: в скрипте значений по умолчанию нет) |
| `LAN_SUBNET` | `192.168.88.0/24` | чей трафик заворачивается в туннель |
| `TUNNEL_GW` | `192.168.88.186` | шлюз туннеля (RaspberryPi) |
| `TABLE` | `vpn` | имя таблицы маршрутизации |
| `DST_LIST` | `vpn-dst` | объединяющий список (его читают mangle/raw) |
| `STAGE_LIST` | `vpn-stage` | служебный список-стейджинг |
| `SCHED_TIME` | `04:30:00` | время ежедневного обновления IP-листов |
| `RPI_HOST`, `RPI_USER`, `RPI_PASS` | — | RaspberryPi; только справка для ручных `ssh`-проверок |
| `VPS_HOST`, `VPS_USER`, `VPS_PASS` | — | VPS; только справка |
| `LOCAL_HOST` | `192.168.88.28` | рабочая машина; скриптом не используется |

Как это работает:

* Параметры `LAN_SUBNET`, `TUNNEL_GW`, `TABLE`, `DST_LIST`, `STAGE_LIST`, `SCHED_TIME`,
  `SYNC_INTERVAL` утилита подставляет **в тексты встроенных RouterOS-скриптов** (`:local
  LAN/GW/TBL/DST/STAGE`, `start-time=`, `interval=`, комментарии `AUTO:<list>`) при каждом
  запуске — править вручную ничего не нужно: поменяли `.env` → запустили `--setup`.
* **Маршрутизируемые ресурсы задаются только в `routing.yml`**: списки сервисов, источники
  IP-листов, домены, wildcard-зоны и приёмочные проверки. В `.rsc` на их месте стоят подстановки
  (`{{LISTS}}`, `{{SRCS}}`, `{{HOSTS}}`, `{{WILD}}`, `{{APPLY_LISTS}}`, `{{CLEANUP_LISTS}}`),
  которые заполняются при каждом запуске. Поэтому новый хост добавляется правкой `routing.yml` и
  повторным `--setup`/`--update` — **без правки кода и без пересборки бинаря**.
* Имена служебных объектов (`vpn-setup`, `vpn-ips-update`, `vpn-ips-apply`, `vpn-dst-build`,
  `vpn-host-sync`, `vpn-cleanup`, тег `vpn-tunnel:`) фиксированы в коде; имена address-list
  задаются в `routing.yml` (`services[].list`).
* Другой файл вместо `.env`: `ENV_FILE=/path/secret.env ./mikrotik-routing --verify`
  (пригодится, если доступы лежат вне каталога проекта).
* Значения можно задать и переменными окружения — файл `.env` их перекрывает.
* Файл можно хранить и с Windows-переносами строк: `\r` срезается при чтении (иначе символ попадал
  бы в пароль и REST-логин ломался).
* `.env` добавлен в `.gitignore`. Какой файл реально использован, видно в `--verify` и в начале
  любого прогона (`env file: ...`, пароль не печатается — `password ***`).
* Если `.env` отсутствует, утилита берёт значения по умолчанию для параметров стенда и печатает
  предупреждение; работать с роутером без логина/пароля она всё равно не сможет (см. ниже).
* Логина/пароля в коде нет вообще: если `MT_USER`/`MT_PASS` пусты, режимы, работающие с роутером
  (`--setup`, `--update`, `--verify`, `--test`, `--cleanup`), завершаются ошибкой
  `RouterOS credentials are not set` и кодом возврата `2`. `--print-rsc` и `--help` доступов не требуют.

---

## Быстрый старт

Сначала доступы (см. [Настройка (.env)](#настройка-env)) и сборка:

```bash
cp .env.example .env                                        # и вписать MT_HOST / MT_USER / MT_PASS
cargo build --release                                       # Rust/Tokio (обе платформы)
cp target/release/mikrotik-routing .                        # бинарь рядом с .env и routing.yml
```

Затем полный прогон «с нуля / поверх текущего состояния» — настройка + обновление списков + тесты:

```bash
wsl.exe -e bash -c "cd /mnt/e/Code/setup-wg-tunnel && ./mikrotik-routing"
```

Перед боевым прогоном полезно посмотреть план команд, ничего не меняя:

```bash
./mikrotik-routing --setup --dry-run    # в stdout — REST-запросы, записи не отправляются
```

Что должно быть в выводе успешного прогона:

```
== Preflight ==
   env file: /mnt/e/Code/setup-wg-tunnel/.env
   settings: http://192.168.88.1/rest (user <логин>, password ***) | LAN 192.168.88.0/24 | tunnel gw 192.168.88.186
             table vpn | list vpn-dst | staging vpn-stage | refresh 04:30:00
   router: RB2011UiAS-2HnD | RouterOS 7.24.4 | uptime ...
   tunnel gateway 192.168.88.186 reachable
== Push RouterOS scripts ==
  RouterOS script 'vpn-ips-update' created|updated
  RouterOS script 'vpn-ips-apply' created|updated
  RouterOS script 'vpn-dst-build' created|updated
  RouterOS script 'vpn-host-sync' created|updated
  RouterOS script 'vpn-setup' created|updated
== Apply configuration (vpn-setup) ==
   vpn-setup finished
== Refresh IP lists (vpn-ips-update) ==
   stage 1/3 vpn-ips-update finished in 37s
   stage 2/3 vpn-ips-apply finished in 28s
   stage 3/3 vpn-dst-build finished in 14s
   vpn-host-sync finished in 2s
== Address lists ==      (vpn-dst: 176, youtube 108, instagram 34, telegram 10, linkedin 18, extra 6)
== Routing == / == Firewall rules tagged 'vpn-tunnel:' == / == Scripts and scheduler ==
== Acceptance tests (https from this host) ==
   PASS ...   (10 строк)
all acceptance tests PASSED
```

Код возврата `0` = всё применилось и все тесты прошли. Проверить: `echo $?`.
Повторный запуск ничего не ломает — это штатный режим (утилита идемпотентна).

---

## Команды

```bash
./mikrotik-routing [режим]
```

| Режим | Что делает |
|-------|------------|
| *(без аргумента)*, `--setup`, `--all` | полный цикл: preflight → заливка RouterOS-скриптов → `vpn-setup` → `vpn-ips-update` + `vpn-ips-apply` + `vpn-dst-build` + `vpn-host-sync` → отчёт + приёмочные тесты |
| `--update`, `--update-only` | только обновить IP-списки сейчас (`vpn-ips-update` → `vpn-ips-apply` → `vpn-dst-build` → `vpn-host-sync`) + показать размеры списков и лог |
| `--verify` | ничего не меняет: печатает routing table/маршрут, правила с тегом `vpn-tunnel:`, скрипты и планировщики, размеры списков, хвост лога `vpn-*` |
| `--test` | только приёмочные тесты (10 URL) с проверкой, что remote IP попадает в `vpn-dst` |
| `--cleanup` | удалить всё, что создала утилита: правила по тегу, списки, таблицу `vpn`, маршрут, оба планировщика, файлы и RouterOS-скрипты |
| `--print-rsc` | напечатать встроенные RouterOS-скрипты `vpn-setup` / `vpn-ips-update` / `vpn-ips-apply` / `vpn-dst-build` / `vpn-host-sync` (для проверки/копипаста) |
| `--print-config` | напечатать эффективную конфигурацию из `routing.yml` (нормализованный YAML); роутер не затрагивается, доступы не нужны. Файл выбирается `--config PATH` или `CONFIG_FILE`. В Rust-версии формат — serde_yaml (отступ 2 пробела, без лишних кавычек), содержимое то же |
| `--dry-run` | **план вместо применения**: печатает REST-запросы, которые отправил бы режим, и ничего не меняет; сочетается с любым режимом (`--setup --dry-run`) |
| `-h`, `--help`, `help` | краткая справка |

Коды возврата: `0` — успех; `1` — ошибка применения конфигурации или обновления списков;
`--test` возвращает число проваленных проверок; неизвестный флаг или пустые доступы → `2`.

`--dry-run` печатает по строке на каждый изменяющий запрос
(`PATCH /system/script/*vpn-setup digest=…`); чтения (GET) при этом идут на роутер — без них план
был бы неточным (`.id` скрипта, размеры списков). Отчёт режима в этом случае пишется в stderr,
а в конце выводится `dry run - N request(s) planned, nothing was sent`.

Дополнительно есть тонкие обёртки (просто вызывают бинарь, удобно для привычных команд):

```bash
bash auto_update_mikrotik_ips.sh            # = ./mikrotik-routing --update
bash auto_update_mikrotik_ips.sh --verify   # = ./mikrotik-routing --verify
bash test-connectivity.sh                   # = ./mikrotik-routing --test
```

Ключевые параметры задаются в `.env` (подробности — в разделе [Настройка (.env)](#настройка-env));
в коде остаются только фиксированные имена объектов и тег `vpn-tunnel:`. Логина/пароля в коде нет:

```ini
MT_HOST=192.168.88.1            # адрес RouterOS REST API
MT_USER=<логин роутера>
MT_PASS=<пароль роутера>
LAN_SUBNET=192.168.88.0/24      # чей трафик заворачивается
TUNNEL_GW=192.168.88.186        # шлюз туннеля (RaspberryPi)
TABLE=vpn                       # имя таблицы маршрутизации
DST_LIST=vpn-dst                # объединяющий список (его читают mangle/raw)
STAGE_LIST=vpn-stage            # служебный список-стейджинг
SCHED_TIME=04:30:00             # время ежедневного обновления IP-листов
SYNC_INTERVAL=5m                # как часто доборы wildcard-имён (*.3ds.modirum.com)
```

> Значения подставляются в тексты встроенных RouterOS-скриптов при каждом запуске, поэтому
> дублировать их вручную не нужно.

---

## Что именно маршрутизируется

**Маршрутизируемые ресурсы задаются только в `routing.yml`.** В `assets/rsc/*.rsc` нет ни одного
имени или адреса: на их месте стоят подстановки (`{{LISTS}}`, `{{SRCS}}`, `{{HOSTS}}`, `{{WILD}}`,
`{{APPLY_LISTS}}`, `{{CLEANUP_LISTS}}`), которые заполняются из конфигурации при каждом
`--setup` / `--update` / `--print-rsc`. Поэтому новый хост добавляется правкой `routing.yml` и
повторным запуском — **без правки кода и без пересборки бинаря**.

Списки наполняются готовыми агрегированными IP-листами из GitHub-репозитория
[ipverse/asn-ip](https://github.com/ipverse/asn-ip) (файлы `ipv4-aggregated.txt` по номеру AS),
которые там обновляются автоматически:

| Список на роутере | Источник | Комментарий |
|-------------------|----------|-------------|
| `vpn-youtube` | AS15169 (Google), AS36040 (Google/YouTube) | YouTube и его CDN (googlevideo) |
| `vpn-instagram` | AS32934 (Meta) | Instagram + FB CDN |
| `vpn-telegram` | AS62041, AS59930, AS44907, AS211157 | Telegram |
| `vpn-linkedin` | AS14413 (LinkedIn) **+** резолв имён на роутере | LinkedIn отдаётся через anycast Cloudflare (104.18.x / 172.64.x), этих адресов в AS14413 нет |
| `vpn-x` | AS13414, AS35995 (X/Twitter) **+** резолв имён на роутере | X/Twitter: `x.com`, `api.x.com`, `twitter.com`, `t.co` и ассеты `*.twimg.com` отдаются через anycast Cloudflare/Fastly (172.66.x, 162.159.x, 146.75.x), которых в ASN-листах нет; AS13414/AS35995 покрывают собственные диапазоны (например `syndication.twimg.com`). Плюс wildcard `*.x.com` |
| `vpn-extra` | только резолв имён на роутере | ресурсы, которых нет ни в одном ASN-листе: `client.cardinaltrusted.com` (3-D Secure / CardinalCommerce), ACS Modirum (`acs[1-3].3ds.modirum.com` + wildcard `*.3ds.modirum.com`) и CDN Guitar Pro (`player-assets` / `assets-wp` / `assets-ps` / `msb-assets` + wildcard `*.guitar-pro.eu`) |
| `vpn-dst` | объединение шести списков выше | именно его читают правила mangle/raw |
| `vpn-stage` | служебный (стейджинг) | пуст между обновлениями |

**Имена, которые резолвит роутер.** Они перечислены в `routing.yml` (`services[].hosts`), а при
заливке превращаются в `:local HOSTS` формата `"<список>|<имя>"` — тот же разделитель `|`, что и
у источников `SRCS`:

```
"vpn-linkedin|linkedin.com"; "vpn-linkedin|www.linkedin.com"; …; "vpn-extra|client.cardinaltrusted.com";
"vpn-x|x.com"; "vpn-x|api.x.com"; …; "vpn-x|*.x.com";
"vpn-extra|acs.3ds.modirum.com"; …; "vpn-extra|*.3ds.modirum.com";
"vpn-extra|player-assets.guitar-pro.eu"; …; "vpn-extra|*.guitar-pro.eu"
```

Резолв устроен не как «одно имя → один адрес», и это важно:

* `:resolve` возвращает **только первую A-запись**, а у имени за Cloudflare их две
  (`client.cardinaltrusted.com` → `104.18.23.157` и `104.18.22.157`), причём Cloudflare отдаёт их в
  разном порядке от запроса к запросу, и клиент соединяется с любой. Поэтому стейджится не только
  результат `:resolve`;
* после резолва скрипт **один раз проходит по кэшу DNS роутера** (`/ip dns cache`) — это тот самый
  кэш, из которого получают ответы клиенты LAN — и добавляет в стейджинг те A-записи, имя которых
  относится к конфигурации **точно**:
  * имя **равно** имени из `hosts`;
  * или имя — это **CNAME-цель** такого имени (до двух переходов): у Cloudflare
    `<хост>.cdn.cloudflare.net`, у Akamai `<хост>.edgekey.net` → `e123.dscb.akamaiedge.net` — там и
    живёт второй anycast-адрес;
  * или имя **входит в wildcard-зону** (заканчивается на `.зона`);
* **поиск «по вхождению» больше не используется.** Раньше A-запись стейджилась, если имя хоста
  встречается где-то внутри имени из кэша, и это ловило чужие домены: запись `t.co` затягивала в
  туннель `avatars.githubusercontent.com` и `quizlet.com` (оба заканчиваются на `t.com`). Из-за этого
  адреса продолжали ходить через туннель, даже когда хост убирали из `routing.yml`;
* `/ip dns cache` — меню со своими особенностями: `find where name=…` там фильтр игнорирует (возвращает
  весь кэш), а `find where type="A"` / `type="CNAME"` работают. Поэтому перебираются записи нужного
  типа, а имена сравниваются уже в скрипте (см. «Диагностика и грабли»).

**Wildcard-имена (`*.зона`).** Запись вида `"vpn-extra|*.3ds.modirum.com"` означает «любое имя этой
зоны». Такую запись роутер **не резолвит** (`*.3ds.modirum.com` — это шаблон, а не имя; `:resolve`
на нём всегда падает) и **не может перечислить** — в DNS нет списка имён зоны. Единственное место, где
имя такой зоны появляется, — **кэш DNS роутера**, и попадает оно туда тогда, когда это имя спросил
клиент LAN. Отсюда два механизма:

* `vpn-ips-update` пропускает wildcard-записи на этапе резолва (в логе
  `*.3ds.modirum.com is a wildcard - taken from the DNS cache`) и добирает их из кэша DNS по
  **суффиксу** (`.3ds.modirum.com`), а не по подстроке — как обычные имена;
* лёгкий скрипт `vpn-host-sync` повторяет тот же добор каждые `SYNC_INTERVAL` (по умолчанию 5 минут),
  чтобы новое имя зоны попало в туннель сразу, а не в 04:30. Он только **добавляет**: устаревшие
  адреса убирает `vpn-ips-apply`, который пересобирает список целиком (и `--update` запускает
  `vpn-host-sync` сразу после применения, так что адреса wildcard-зон возвращаются в том же прогоне).

**Зачем это Modirum.** Зона `3ds.modirum.com` — не открытый wildcard (проверено DoH-запросами:
произвольное имя отдаёт NXDOMAIN, а сам `3ds.modirum.com` — пустой ответ). Реально существуют
`acs.3ds.modirum.com` … `acs3.3ds.modirum.com` (`185.42.168.143-146`) — ACS-кластер 3-D Secure
Modirum MDpay. Они перечислены в `HOSTS` явно (резолвятся каждую ночь, участвуют в тестах), а запись
`*.3ds.modirum.com` — страховка: если ACS выдаст браузеру новое имя той же зоны (например `acs4…`),
оно подхватится из кэша DNS. Напрямую (мимо туннеля) ACS недоступен: `curl` с роутера на
`https://acs.3ds.modirum.com/robots.txt` не проходит, а через туннель тот же запрос отдаёт `200` —
это и есть доказательство, что ресурс реально ходит через туннель.

**Зачем это Guitar Pro.** Зона `guitar-pro.eu` устроена так же (открытого wildcard в DNS нет:
произвольное имя и `www` → NXDOMAIN, сам `guitar-pro.eu` → пустой ответ), но причина другая — ресурс не
заблокирован, а должен ходить через туннель по требованию владельца стенда. Реальные имена (найдены по
Certificate Transparency и проверены DoH-запросами): `player-assets`, `player-assets-staging`,
`player-assets-dev`, `assets-wp`, `assets-ps`, `msb-assets`, `msb-assets-dev`, `msb-assets-staging` —
это CDN ассетов Guitar Pro. Все они отдают **одну и ту же** пару anycast-адресов Cloudflare
(`104.21.77.55`, `172.67.204.213`), поэтому в `HOSTS` достаточно продакшн-имён (`player-assets`,
`assets-wp`, `assets-ps`, `msb-assets`): резолв любого из них кладёт в `vpn-dst` оба адреса, и трафик
остальных имён зоны (включая `-dev`/`-staging`, они на тех же адресах) идёт через туннель уже с первого
запроса. Запись `*.guitar-pro.eu` — страховка на случай, если CDN переедет на новые имена или адреса.

**Зачем это X (x.com).** `x.com`, `www.x.com`, `api.x.com`, `twitter.com`, `t.co`, `upload.twitter.com`
и ассеты (`abs` / `pbs` / `video` / `ton`.twimg.com, `cdn.syndication.twimg.com`) отдаются через
anycast Cloudflare и Fastly. Наблюдения: Cloudflare — `172.66.0.227`, `162.159.140.229` (у
`api.x.com` — через CNAME `dynamic.x.com.cdn.cloudflare.net`), Fastly — `151.101.194.146` для
`x.com` и `146.75.116.158-159` для ассетов. X периодически меняет пару адресов, поэтому новый адрес
подхватывает полный резолв (`--update` или ночной прогон); `vpn-host-sync` добирает только
wildcard-зоны (`*.x.com`), apex `x.com` он не покрывает. Ни этих адресов, ни ассетов нет ни в одном
ASN-листе, поэтому имена перечислены в `hosts` (`routing.yml`) и резолвятся на роутере; `AS13414` и
`AS35995` добавляют собственные диапазоны X (`syndication.twimg.com` — `104.244.42.x`). Wildcard
`*.x.com` — страховка для остальных имён зоны (клиент спросил имя → оно в кэше DNS → адрес в туннеле).
Напрямую с этой машины `x.com` не открывается вообще (TLS-таймаут, `curl` возвращает `000`), а через
туннель `https://x.com/robots.txt` отдаёт `200` и `User-agent: *` — это и есть доказательство маршрута.

Размеры списков после последнего обновления: `vpn-dst` 201, `vpn-youtube` 111, `vpn-instagram` 34,
`vpn-telegram` 10, `vpn-linkedin` 16, `vpn-x` 22 (14 префиксов AS13414/AS35995 + адреса
Cloudflare/Fastly только тех имён, что перечислены в `routing.yml`), `vpn-extra` 8 (четыре адреса
Modirum + два anycast-адреса Cardinal/Cloudflare + два anycast-адреса Guitar Pro). Цифры меняются
вместе с данными на GitHub — актуальные всегда видны в `--verify`.

---

## Обновление IP-списков по расписанию

Обновление выполняет **сам роутер**: RouterOS-скрипт `vpn-ips-update` скачивает листы через
`/tool fetch`, парсит их, резолвит имена из `HOSTS` (сгенерирован из `routing.yml`) и складывает всё в `vpn-stage`;
`vpn-ips-apply` пересобирает по нему списки сервисов, `vpn-dst-build` — объединяющий `vpn-dst`.
Внешний сервер для этого не нужен, расписание работает без участия компьютера.

* Планировщик: `name=vpn-ips-update`, `start-time=04:30:00`, `interval=1d`,
  `on-event="/system script run vpn-ips-update; /system script run vpn-ips-apply; /system script run vpn-dst-build"`
  (три стадии подряд). Текст `on-event` генерируется `vpn-setup`, поэтому после обновления утилиты
  до версии с `vpn-dst-build` нужен один `--setup` (или ручная правка планировщика) — иначе ночной
  прогон останется двухстадийным, а `vpn-dst` будет обновляться только через `--update`.
* Второй планировщик: `name=vpn-host-sync`, `interval=5m`, `on-event="/system script run vpn-host-sync"`
  — частый добор wildcard-имён (`*.3ds.modirum.com`, `*.guitar-pro.eu`) из кэша DNS. Если добавлять нечего,
  скрипт молчит и ничего не пишет в лог; при добавлении — `vpn-host-sync: vpn-extra + <addr>/32 (<имя>)`.
  Частота задаётся `SYNC_INTERVAL` в `.env` и применяется через `--setup`.
* Ограничение `vpn-host-sync`: он видит **только кэш DNS**. Если адрес wildcard-зоны убрать из списков, а
  запись имени в кэше уже истекла (у Cloudflare-имён `*.guitar-pro.eu` TTL 300 с), вернуть его сможет лишь
  тот, кто резолвит имя заново — ночной прогон или `--update`. Проверено на стенде: после `--update` кэш
  свежий и удалённый `104.21.77.55` (`player-assets.guitar-pro.eu`) возвращается одним запуском
  `vpn-host-sync`, а без прогретого кэша скрипт молчит — и это правильное поведение, а не сбой.
* Обновить, не дожидаясь расписания: `./mikrotik-routing --update`.
* Изменить время: поменять `SCHED_TIME` в `.env` и запустить `--setup` — планировщик пересоздастся
  (значение подставляется во встроенный `vpn-setup.rsc` автоматически, править его вручную не нужно).
* Поведение при сбое: если не скачался ни один источник, стейджинг пуст, в лог попадает
  `vpn-ips-apply: nothing staged, keeping the existing lists`, а списки остаются прежними
  (частичные сбои считаются в `failed sources/hosts: N` у `vpn-ips-update`).
* **Неполный стейджинг не сокращает списки.** Если для списка упала загрузка источника или не
  разрешилось имя, `vpn-ips-update` выбрасывает стейджинг этого списка (в логе
  `<list> is incomplete - its live list keeps the previous entries`), и `vpn-ips-apply` оставляет
  его как есть (`<list> = N entries (nothing staged, list kept)`). Раньше в такой ситуации список
  пересобирался из неполного набора: ночной прогон 2026-11-14 с `failed sources: 2` оставил от
  `vpn-youtube` 47 записей вместо 107. Теперь сокращение возможно только вместе с конфигурацией:
  адрес уходит из списка, когда он перестал выводиться из `routing.yml`, а не когда сеть подвела.
* Строки в логе роутера (видны в `--verify`): `staged N prefixes for <list>`,
  `resolved <host> -> <ip>`, `DNS cache scanned (297 A records, 14 staged)`,
  `<list> is incomplete - its live list keeps the previous entries`,
  `N of 6 list(s) staged completely`, `staged 172 entries, failed sources/hosts: 1`, `done` — это
  стадия 1 (`vpn-ips-update`); `vpn-linkedin = 18 entries (18 staged, 0 duplicate(s) skipped)`,
  `vpn-linkedin = 16 entries (nothing staged, list kept)`, `done` — стадия 2 (`vpn-ips-apply`);
  `vpn-dst-build: vpn-dst = 202 entries (202 added, 0 duplicate(s) skipped)`, `done` — стадия 3.
* Ночное обновление подтверждено логом роутера: `2026-10-08 04:30:31 … vpn-youtube = 108 entries …`
  → `vpn-ips-update: done` — то есть списки обновляются без участия компьютера (запись сделана до
  разделения обновления на стадии, поэтому в логе одно имя скрипта).
* Несколько `failed sources` в отчёте — не ошибка: если один из ASN-файлов недоступен,
  остальные источники всё равно попадают в списки (в реальном ночном прогоне было
  `failed sources: 1`, при этом все четыре списка наполнились).
* Счётчик `duplicates` — это адреса, которые уже есть в списке под другим комментарием
  (например, добавленные вручную): они не перезаписываются и ошибкой не считаются.

### Почему обновление состоит из трёх стадий

RouterOS **обрывает скрипт, запущенный через REST API, ровно через 60 секунд**: ответ приходит
`{"detail":"Session closed","error":400,"message":"Bad Request"}`, и скрипт действительно убивается
на середине (проверено на этом стенде: `:delay 80s` в скрипте, запущенном `POST /system/script/run`,
до конца не доходит). Полный цикл обновления в 60 секунд не укладывается — на RB2011 это
скачивание источников (~25 с) + резолв и проход по кэшу DNS (~10 с) + перенос в списки (~25 с) +
пересборка `vpn-dst` (~15 с). Поэтому обновление разбито так, чтобы **каждый REST-вызов
укладывался в лимит**:

| Стадия | RouterOS-скрипт | Что делает | Время |
|--------|-----------------|------------|-------|
| 1 | `vpn-ips-update` | скачивает листы, парсит, резолвит имена, наполняет `vpn-stage` | ~35 с |
| 2 | `vpn-ips-apply` | пересобирает списки сервисов из `vpn-stage`, убирает записи удалённых списков | ~25 с |
| 3 | `vpn-dst-build` | пересобирает объединяющий `vpn-dst` из списков сервисов | ~15 с |
| 4 | `vpn-host-sync` | добирает wildcard-имена из кэша DNS (обычно делать нечего) | ~2 с |

* `--update` делает **четыре** REST-вызова (по одному на стадию) и печатает время каждой:
  `stage 1/3 vpn-ips-update finished in 37s`, `stage 2/3 vpn-ips-apply finished in 25s`,
  `stage 3/3 vpn-dst-build finished in 14s`.
* Планировщик запускает первые три стадии одной строкой (`;`), `vpn-host-sync` идёт отдельным
  планировщиком раз в 5 минут — ограничение 60 с относится только к REST-сессии, у планировщика её
  нет.
* Побочная польза: `vpn-ips-apply` никогда не смешивает «свежие» и «старые» данные — он применяет
  ровно то, что лежит в `vpn-stage`, а `vpn-dst-build` строит объединяющий список только по живым
  спискам сервисов.

---

## Приёмочные тесты

`--test` (и полный прогон в конце) берёт проверки из `tests:` в `routing.yml` (сейчас это 11
HTTPS-запросов с этого хоста) и проверяет не только
код ответа, но и «валидность» контента и то, что трафик реально ушёл в туннель:

| Тест | URL | Маркер в теле | Мин. размер | Допустимые коды |
|------|-----|---------------|-------------|-----------------|
| youtube | `https://www.youtube.com/` | `youtube` | 20 000 B | `200` |
| googlevideo | `https://redirector.googlevideo.com/report_mapping` | — | 100 B | `200` |
| instagram | `https://www.instagram.com/` | `instagram` | 20 000 B | `200` |
| cdninstagram | `https://static.cdninstagram.com/robots.txt` | — | 100 B | `200` |
| linkedin | `https://www.linkedin.com/legal/user-agreement` | `linkedin` | 20 000 B | `200` |
| telegram | `https://telegram.org/` | `telegram` | 5 000 B | `200` |
| tme | `https://t.me/telegram` | `telegram` | 2 000 B | `200` |
| cardinal | `https://client.cardinaltrusted.com/` | — | 100 B | `200`, `403` |
| modirum | `https://acs.3ds.modirum.com/robots.txt` | `User-agent` | 10 B | `200` |
| guitarpro | `https://assets-wp.guitar-pro.eu/robots.txt` | `User-agent` | 10 B | `200` |
| x | `https://x.com/robots.txt` | `User-agent` | 10 B | `200` |

Про Modirum отдельно: запрос «в корень» (`https://acs.3ds.modirum.com/`) как приёмочный тест **не
годится** — ACS сбрасывает поток на простой GET (это адрес, куда 3DS-флоу делает POST), и `curl`
возвращает код `000`; принять `000` в допустимые нельзя, потому что так же выглядит и заблокированный
прямой доступ. А `robots.txt` тот же ACS отдаёт нормально (`200`, тело `User-agent: *` / `Disallow: /`),
и заодно доказано, что напрямую (мимо туннеля) этот же запрос не проходит.

Про LinkedIn: корень `https://www.linkedin.com/` теперь отвечает **не браузеру** Cloudflare-challenge
(`403`, 5 КБ, `<title>Just a moment...</title>`), поэтому тест идёт на публичную страницу
`/legal/user-agreement` — она отдаётся нормально (`200`, ~180 КБ, в `<title>` есть `LinkedIn`).
Проверка маршрутизации от этого не страдает: remote IP по-прежнему обязан быть в `vpn-dst`.

Про X: прямой доступ к `x.com` с этого хоста не проходит (TLS-таймаут, код `000`), поэтому тест идёт на
`https://x.com/robots.txt` — через туннель он отдаёт `200`, тело `User-agent: *`; remote IP (любой
актуальный адрес X — например `151.101.194.146` или anycast Cloudflare) обязан быть в `vpn-dst`.

Для каждого запроса проверяются четыре условия:

1. HTTP-код входит в список допустимых (`200` везде, кроме `client.cardinaltrusted.com`: он за
   Cloudflare и на простой GET отвечает `403` — здесь проверяется маршрутизация, а не код ответа);
2. размер тела ≥ минимума (отсекает пустые ответы и заглушки провайдера);
3. наличие ожидаемого маркера в теле (`200` без валидного контента — не успех);
4. **remote IP ответа попадает в `vpn-dst`** — это и есть доказательство, что соединение шло через туннель,
   а не напрямую.

Вывод — таблица со `PASS`/`FAIL` и причиной (`http-403`, `size<20000`, `marker`, `not-tunnelled`),
в конце `all acceptance tests PASSED` либо `N acceptance test(s) FAILED`. Код возврата — число
проваленных тестов. Запуск отдельно: `./mikrotik-routing --test` (Windows: `.\mikrotik-routing.exe --test`)
или `bash test-connectivity.sh`.

> Тесты запускаются **только с этого хоста** (192.168.88.28) — с роутера/RaspberryPi/VPS они не нужны
> и не имеют смысла: там своя таблица маршрутизации.

---

## Файлы проекта

| Файл | Назначение |
|------|------------|
| `src/` | **Rust/Tokio-реализация:** `main.rs` (режимы, `--dry-run`, коды возврата), `config.rs` (`.env`), `routing.rs` (`routing.yml` + валидация), `ros.rs` (REST-клиент), `rsc.rs` (встроенные тексты и подстановки), `report.rs` (отчёт), `modes/` (режимы), `ping.rs`, `net.rs`, `sha256.rs`, `console.rs` |
| `Cargo.toml`, `Cargo.lock` | крейт `mikrotik-routing` (Tokio, reqwest+rustls, serde/serde_json/serde_yaml); `target/` в git не хранится |
| `assets/rsc/` | шаблоны RouterOS-скриптов `vpn-setup` / `vpn-ips-update` / `vpn-ips-apply` / `vpn-dst-build` / `vpn-host-sync` / `vpn-cleanup` (встраиваются в бинарь через `include_str!`): ресурсы подставляются из `routing.yml`, параметры стенда — из `.env` |
| `.env` | **(в git не хранится)** логины/пароли и параметры стенда; читается рядом с бинарём |
| `.env.example` | шаблон `.env` без секретов: `cp .env.example .env` и вписать свои значения |
| `routing.yml` | **конфигурация маршрутизации** (секретов нет): параметры роутера, сервисы, источники IP-листов, домены, wildcard-зоны, приёмочные проверки; загрузка и проверка — `--print-config` |
| `routing.example.yml` | шаблон `routing.yml` для нового стенда |
| `.gitignore` | игнорирует `.env`, локальные логи, собранные бинари и `target/` |
| `auto_update_mikrotik_ips.sh` | обёртка: `--update` (обновить IP-списки) / `--verify` |
| `test-connectivity.sh` | обёртка: `--test` (приёмочные тесты) |
| `AGENTS.md` | краткая памятка для AI-агентов/разработчиков: как запускать, проверять и что нельзя ломать |
| `SCRIPT-FLOW.md` | диаграммы Mermaid: поток выполнения — режимы, `vpn-setup`, стадии обновления списков, `vpn-host-sync`, тесты, снос |
| `README.md` | этот документ: как работает, как запускать, диагностика, история |

---

## Как добавить ресурс или свой IP

**Разовый адрес (вручную).** Добавьте запись с любым комментарием, кроме `AUTO:*`:

```
/ip firewall address-list add list=vpn-dst address=203.0.113.7/32 comment="my-office"
```

Такую запись **переживает `--update`** (updater удаляет только `AUTO:*`), а если тот же адрес
пришёл из GitHub — он попадёт в счётчик `duplicates`. Но помните: **полный `--setup` очищает
управляемые списки** (все списки сервисов из `routing.yml`, объединяющий `vpn-dst`, служебный
`vpn-stage`, а также легаси-списки `toVPN*`), поэтому ручная запись в `vpn-dst` после
`--setup` пропадёт — её нужно добавить заново.

**Адрес, который должен выжить при любом запуске.** Заведите собственный список и своё правило
(утилита трогает только списки, перечисленные в `routing.yml`, плюс `vpn-dst`/`vpn-stage`, и правила
с тегом `vpn-tunnel:`):

```
/ip firewall address-list add list=my-vpn-extra address=203.0.113.7/32 comment="my-office"
/ip firewall mangle add chain=prerouting action=mark-routing new-routing-mark=vpn \
   passthrough=yes src-address=192.168.88.0/24 dst-address-list=my-vpn-extra \
   comment="my: extra tunnel destinations"
```

Такой адрес пойдёт в туннель (таблица `vpn` уже существует), и ни `--setup`, ни `--update`,
ни `--cleanup` его не удалят.

Для своего списка стоит продублировать и правила `raw notrack` — в скрипте они привязаны к
`vpn-dst`, а без них возможны обрывы из-за conntrack на асимметричном пути:

```
/ip firewall raw add chain=prerouting action=notrack src-address=192.168.88.0/24 dst-address-list=my-vpn-extra comment="my: notrack out"
/ip firewall raw add chain=prerouting action=notrack src-address-list=my-vpn-extra dst-address=192.168.88.0/24 comment="my: notrack in"
```

Правило `filter accept connection-state=...,untracked` уже ставит `vpn-setup` (оно не привязано к
спискам), поэтому дополнительно ничего пропускать не нужно.

Для полноты можно продублировать адрес в `vpn-<service>`-список, если важно видеть его
в разбивке по сервисам; для самой маршрутизации достаточно `vpn-dst`.

**Новый ресурс / источник IP-листов.** Всё, что маршрутизируется, задаётся **только** в
`routing.yml`; `assets/rsc/*.rsc` — шаблоны без имён и адресов.

1. добавьте сервис (или допишите в существующий) в `services`:

   ```yaml
   - name: x
     list: vpn-x
     sources:
       - https://raw.githubusercontent.com/ipverse/asn-ip/master/as/13414/ipv4-aggregated.txt
     hosts:
       - x.com
       - api.x.com
     wildcards:
       - "*.x.com"
   ```

   `list` — имя address-list на роутере; `sources` — https-файлы с префиксами; `hosts` — имена,
   которые роутер резолвит сам; `wildcards` — зоны, имена которых добираются из кэша DNS;
2. добавьте приёмочную проверку в `tests` (`name`, `url`, `marker`, `min_size`, `codes`) — `--test`
   возьмёт её прямо из конфигурации;
3. проверьте файл: `./mikrotik-routing --print-config` (валидация и нормализованный YAML);
4. посмотрите, что получится на роутере, ничего не меняя: `./mikrotik-routing --print-rsc` — в
   текстах уже подставлены ваши списки, источники, имена и wildcard-зоны;
5. примените: `./mikrotik-routing --setup` (полная пересборка) или `./mikrotik-routing --update`
   (только обновить списки). **Пересобирать бинарь не нужно** — `routing.yml` читается при запуске;
6. убедитесь в `--verify`, что список наполнился, и в `--test`, что новая проверка проходит.

Шаблон URL — обычный текстовый файл с одним префиксом в строке; строки с `#` и `:` (комментарии
и IPv6-заголовки) отбрасываются, `\r` в конце строк срезается.

Если имена зоны известны заранее (Certificate Transparency + DoH), перечислите их в `hosts`: адреса
попадут в туннель с первого запроса, а `wildcards` останется страховкой. Wildcard-зоны из
`routing.yml` автоматически попадают и в `vpn-ips-update` (`HOSTS`), и в `vpn-host-sync` (`WILD`) —
дублировать их в коде не нужно. Помните, что до первого запроса клиента адресов у wildcard-зоны не
будет: пока имя никто не спросил, роутер о нём не знает.

**Как убрать ресурс.** Достаточно удалить его из `routing.yml` и применить конфигурацию — отдельного
режима «удалить» нет:

1. удалите имя из `hosts` / зону из `wildcards` (или весь сервис из `services`);
2. `./mikrotik-routing --update` — каждый список, для которого стейджинг завершился без ошибок,
   пересобирается из конфигурации: адреса удалённого имени уходят из `vpn-<list>` и из `vpn-dst`
   (в `--test` такой адрес больше не считается «в туннеле»). Если удалён целый сервис, его записи
   удаляются как «осиротевшие»:
   `vpn-ips-apply: removed N stale entries of list(s) not in routing.yml: vpn-old;`;
3. `./mikrotik-routing --verify` — размер списка уменьшился на удалённые адреса.

`--setup` для этого не нужен (он дополнительно чистит управляемые списки и требует полного
наполнения заново). Два случая, когда «хост удалён, а он всё равно в туннеле» — это не ошибка:

* хост входит в **wildcard-зону**, которая осталась в `routing.yml` (например `acs3.3ds.modirum.com`
  при `*.3ds.modirum.com`): зона означает «любое имя в ней», поэтому убирать надо и зону;
* адрес этого хоста принадлежит **другому** имени/сервису конфигурации (общий anycast-адрес
  Cloudflare, например `104.21.77.55` у всех имён `guitar-pro.eu`) — адрес остаётся, пока его
  выводит хотя бы одна запись конфигурации.

Список, который после удаления ресурса остался пустым, продолжает существовать с нулём записей:
маршрутизации это не мешает (mangle/raw читают `vpn-dst`), а полностью убрать такие списки можно
`--cleanup`.

---

## Диагностика и грабли

Всё ниже — реальные проблемы, найденные при отладке этого стенда, и их решения.

**Скрипт, запущенный через REST, убивается через 60 секунд.** `POST /system/script/run` держит
соединение до конца работы скрипта, но ровно на 60-й секунде отвечает
`{"detail":"Session closed","error":400,"message":"Bad Request"}`, и скрипт **действительно
обрывается** на середине (проверено `:delay 80s` — до конца не доходит). Отсюда и три стадии
обновления (`vpn-ips-update` → `vpn-ips-apply` → `vpn-dst-build`) и их тайминги в `--update`. Если в
выводе появилось `Session closed` — скрипт не доделал работу; для стадии 2 часть списков осталась
прежней, для стадии 3 — `vpn-dst` не обновлён (повторный `--update` всё выправит), для стадии 1 — в
`vpn-stage` лежит неполный набор.

**Разовый `{"detail":"interrupted"}` на REST-запуске.** На стенде один раз встретилось: 
`POST /system/script/run` обрывает работающий скрипт с ответом
`{"detail":"interrupted","error":400,"message":"Bad Request"}` — это не ошибка скрипта, он успевает
сделать часть работы и останавливается на середине (по логу видно, где именно: в тот раз — перед
проходом по кэшу DNS). Лечится повторным `--update`. Помните: `--setup` перед обновлением
**очищает** управляемые списки, поэтому обрыв стадии 1 сразу после `--setup` оставит списки пустыми
(в тестах будет `vpn-dst entries: 0`) — скрипт предупреждает об этом строкой
`if this followed --setup the lists are empty now - run --update again`.

**Ошибки RouterOS-скрипта не попадают в лог роутера.** Если скрипт запущен через REST API
(`POST /system/script/run`), текст ошибки возвращается **в теле HTTP-ответа**, а не в `/log`.
Скрипт это отслеживает и печатает `RouterOS script '<name>' failed: {"error":...}` — читайте
именно этот текст; смотреть лог роутера бесполезно.

**`cannot talk to the RouterOS REST API`** (preflight не проходит).
Проверьте: доступность адреса из `MT_HOST` (`ping`), логин/пароль `MT_USER` / `MT_PASS` в `.env`
(и что файл вообще найден — в выводе есть строка `env file: ...`), что включён сервис `www`
(`/ip service print`) и что запрос идёт на `http://<MT_HOST>/rest`.

**Правка `.env` в Windows-редакторе.** Файл можно хранить с CRLF — скрипт читает его через копию
со срезанными `\r`. Но лишний пробел в конце значения (`MT_PASS=secret `) он не уберёт: значение
берётся как есть.

**`fib=yes` — синтаксическая ошибка.** В RouterOS 7.23 `fib` это флаг, а не параметр:
`/routing table add name=vpn fib`. Вариант `fib=yes` возвращает
`expected end of command`.

**Транзиентный `404` на `/system/script/run`.** Сразу после `PATCH /system/script` первый запуск
иногда отвечает `"error":404` / `script not found` (скрипт ещё не переиндексирован). Скрипт сам
делает одну повторную попытку по имени; если в выводе появилось
`first start failed, retry succeeded` — это нормально.

**`already have such entry`.** Один и тот же адрес, добавленный в список с другим комментарием
(например, вручную), вызывает ошибку при `add`. Она перехвачена и считается как `duplicate(s) skipped`
— обновление из-за неё не падает, ручная запись сохраняется.

**`/ip dns cache` не фильтруется по `name`.** `find where name=<имя>` в этом меню **игнорирует**
условие и возвращает весь кэш (на стенде это давало 300+ «найденных» записей на одно имя), а имя
внутри кэша хранится с точкой на конце. Зато `find where type="A"` работает: скрипт перебирает
только A-записи и сравнивает имена сам (`:find $dn $h`). `print as-value` для этого меню тоже не
годится — возвращает пустые словари.

**Ложный `cannot resolve <host>`.** Резолвер на нагруженном роутере иногда не отвечает с первого
раза, из-за чего хостенейм пропадал из `vpn-linkedin` на сутки. Теперь `:resolve` повторяется
3 раза с паузой 2 с, а успешный резолв логируется **до** попытки `add` (иначе при совпадении
anycast-адреса двух имён лог вводил в заблуждение).

**Wildcard-имя (`*.зона`) резолвить нельзя.** `:resolve "*.3ds.modirum.com"` — это не имя, а шаблон:
вызов всегда падает, и если такой вызвать «как есть», в отчёте появится фиктивный
`cannot resolve *.3ds.modirum.com`. Поэтому wildcard-записи в `HOSTS` распознаются по ведущей `*`,
пропускаются в цикле резолва (в логе `*.3ds.modirum.com is a wildcard - taken from the DNS cache`) и
добираются только из кэша DNS роутера — причём по суффиксу (`.3ds.modirum.com`), а не по подстроке.
Практическое следствие: **пока ни один клиент LAN не спросил имя этой зоны, адресов у wildcard-записи
нет** — и это нормально, роутер физически не может «перечислить» зону. Проверка суффикса сделана
через `:pick` (сравнение хвоста строки), потому что `ends-with` в RouterOS нет.

**`/32` в списке адресов хранится без маски.** `address=185.42.168.145/32` при добавлении
нормализуется в `185.42.168.145`, и в JSON API видно уже `"address":"185.42.168.145"`. Из-за этого
`find where list=X and address=<ip>/32` не находит запись: сравнение в `vpn-host-sync` сначала
пробует адрес **без** маски и только потом с ней — иначе каждая пятиминутная проверка «не находила»
уже существующие адреса и в лог попадало `+ <ip>` («добавлено»), хотя добавить не удавалось
(`already have such entry` съедался `on-error`).

**`find where address=…` и `get <id> …` на этом роутере дорогие.** Один запрос
`/ip firewall address-list find where list=X and address=<ip>` на RB2011 (~600 записей в списках)
занимает около секунды, а `get` свойства по id каждой записи — тем более: проход «взять `list` у всех
400 AUTO-записей» занимал ~15 с, из-за чего стадия применения упиралась в 60-секундный лимит REST.
Поэтому скрипты обходятся без этого: дубликаты в `vpn-ips-apply` определяются по ошибке `add`
(дешёвая операция), а осиротевшие списки ищутся только по «дешёвому» признаку — сравнению общего
числа AUTO-записей с суммой записей известных списков.

**Пара (list, address) в address-list уникальна.** Две записи с одним и тем же адресом в одном списке
существовать не могут, даже если у них разные комментарии, — попытка добавить вторую даёт
`already have such entry`. Поэтому, например, нельзя пометить в `vpn-stage` несколько «готовых»
списков записями `address=0.0.0.0` с разными комментариями (на этой грабле была построена первая
версия синхронизации стадий; теперь стадия 1 просто выбрасывает стейджинг неполного списка).

**Комментарий `#` в RouterOS-скрипте — только отдельной строкой.** `:set zone ... # пояснение`
даёт `expected end of command (line N column M)`, и REST-запуск скрипта падает целиком (так падал
`vpn-host-sync` при первом заходе — ошибка возвращается в теле HTTP-ответа и печатается как
`RouterOS script 'vpn-host-sync' failed`). Тексты скриптов лежат в `assets/rsc/*.rsc` — соблазн
поставить комментарий «в хвост» строки велик, не делайте этого.

**Свежий `PATCH` иногда читается как старый.** Сразу после записи `GET /system/script` может
вернуть предыдущий `source` (кэш). Подождите/перечитайте — «устаревший» размер скрипта в отчёте
не означает, что залилась старая версия.

**Долгие прогоны через PowerShell.** `--setup` и `--update` идут 1–2 минуты, а `wsl.exe` может
оборвать вывод, если команда запущена в интерактивной сессии. Удобнее писать вывод в файл:

```powershell
Start-Process wsl.exe -ArgumentList '-e','bash','-c','cd /mnt/e/Code/setup-wg-tunnel && ./mikrotik-routing --setup > /tmp/setup.out 2>&1'
```

и потом читать `/tmp/setup.out`. Обрыв клиента посреди прогона не ломает роутер (скрипты на нём
доигрывают или обрываются по 60-секундному лимиту), но повторный запуск лучше делать после того,
как прежний закончился: два полных `--setup` подряд перегружают RB2011.

**Тесты: `NOT in vpn-dst`.** Адрес, к которому подключился curl, отсутствует в списке — запустите
`--update`, затем сравните: `--verify` (размер `vpn-dst`) и IP из строки теста. Часто помогает
проверить, что имя действительно обслуживается нужным AS (например, LinkedIn через Cloudflare).

**Списки пустые после обновления.** Смотрите `failed sources: N` в логе — если N равно числу
источников, роутер не смог скачать GitHub (DNS/HTTPS на роутере). Списки при этом остаются
прежними, конфигурация не рушится.

**Симметричность.** Если после «правильной» конфигурации соединения рвутся, проверьте, что на
роутере действительно есть правила `raw notrack` и `filter accept ... untracked`: без них
асимметричный путь (запрос через туннель, ответ напрямую от RaspberryPi) ломается на conntrack.

---

## Полный снос конфигурации

```bash
./mikrotik-routing --cleanup
```

Удаляется **всё, что создал скрипт**: правила mangle/raw/filter с тегом `vpn-tunnel:`
(включая легаси-правила непроверенных экспериментов), списки `vpn-*`, `toVPN*`, таблица `vpn`
и маршрут в ней, планировщики `vpn-ips-update` и `vpn-host-sync`, файлы `vpn-*` на роутере, записи
`AUTO:*` в списках, которых уже нет в `routing.yml`, и сами RouterOS-скрипты `vpn-setup` /
`vpn-ips-update` / `vpn-ips-apply` / `vpn-dst-build` / `vpn-host-sync` / `vpn-cleanup`.

Не трогается: интернет-доступ, WAN/LAN, DHCP/DNS роутера, остальные правила firewall, а также
настройка туннеля на RaspberryPi и VPS (их снос — вне задачи этого скрипта).

Возврат в рабочее состояние после сноса — обычный `./mikrotik-routing` (полный цикл).

---

## Стенд и доступы

| Хост | Адрес | Роль |
|------|-------|------|
| MikroTik | 192.168.88.1 (LAN `bridge`), WAN `ether1` 172.30.201.30 | роутер, DHCP/DNS, маркировка и маршрутизация в туннель |
| RaspberryPi | 192.168.88.186 (`raspberrypi.local`), `eth0` | шлюз туннеля: `openconnect` → VPS, `tun0` 10.10.20.36/32 |
| VPS | 132.243.249.112 | сервер OpenConnect VPN |
| Windows/WSL (localhost) | 192.168.88.28 (DHCP; шлюз и DNS — 192.168.88.1) | рабочая машина: отсюда запускается `mikrotik-routing` и тесты |

**Логины и пароли всех хостов лежат только в `.env`** (`MT_USER`/`MT_PASS`, `RPI_USER`/`RPI_PASS`,
`VPS_USER`/`VPS_PASS`) — см. [Настройка (.env)](#настройка-env). В коде, в этом README и в репозитории
секретов нет.

Детали стенда:

* MikroTik: RB2011UiAS-2HnD, RouterOS 7.24.4 (mipsbe; схема проверялась и на 7.23.2), интерфейсы
  `ether1` (WAN) и `bridge` (LAN); REST API — `http://192.168.88.1/rest` (сервис `www`).
* RaspberryPi: сам ходит в сеть через `192.168.88.1` (default, metric 100), а для Google/Telegram
  у него свои маршруты через `tun0` — поэтому роутеру достаточно указать его шлюзом.
* VPN-подсеть VPS: `10.10.20.0/24` (адрес RPi в туннеле — `10.10.20.36/32`).

---

## Приложение: требования, история, результаты

### Исходные требования

1. Трафик YouTube, Instagram, LinkedIn и Telegram заворачивать в **уже существующий** туннель
   RaspberryPi → VPS; остальной трафик — как обычно.
2. Настройка MikroTik выполняется **перезапускаемым скриптом**: повторный запуск ничего не ломает.
3. IP-адреса сервисов берутся из готовых списков на GitHub (ipverse/asn-ip) и обновляются
   **по расписанию на самом роутере**, без участия компьютера.
4. Критерий приёмки: `curl` на ресурсы отдаёт `200` с валидным контентом, а адрес ответа попадает
   в туннельный список; тесты запускаются с рабочей машины (192.168.88.28), а не с роутера/RPi/VPS.
5. Доступы и результаты фиксируются в файлах проекта: сейчас это `.env` (секреты) и этот README.

### Что было не так до этой настройки (и как исправлено)

1. **Instagram — сотни /32.** Агрегированные CIDR из AS32934: 33 записи вместо сотни /32.
2. **LinkedIn — мало записей.** AS14413 (13 диапазонов) + DNS-резолв восьми хостов LinkedIn
   на роутере: часть трафика идёт через Cloudflare (104.18.x / 172.64.x), которых в AS14413 нет.
3. **Дублирование маршрутов.** Подход «маршрут на каждый префикс» (172 записи в main) заменён одним
   списком `vpn-dst`, одной таблицей `vpn` и маркировкой mangle.
4. **Не было автообновления.** Добавлены скрипт `vpn-ips-update`, планировщик (04:30) и ручной `--update`.
5. **Не было правил firewall для асимметричного пути.** Добавлены `raw notrack` (в обе стороны) и
   `filter accept connection-state=...,untracked`.
6. **Терялся второй anycast-адрес Cloudflare.** `:resolve` возвращает только **первую** A-запись, а у
   Cloudflare-имён их две и порядок ответа меняется от запроса к запросу. Из-за этого часть соединений
   к `www.linkedin.com` шла напрямую. Теперь после резолва скрипт один раз проходит по кэшу DNS
   роутера и стейджит **все** A-записи имени (включая CNAME-цель `<хост>.cdn.cloudflare.net`).
7. **`client.cardinaltrusted.com` не был в списках вообще.** Ни один ASN-лист его не покрывает, поэтому
   имя добавлено в `:local HOSTS` как `vpn-extra|client.cardinaltrusted.com` — новый список
   `vpn-extra` (не мешает разбивке по сервисам) и восьмой приёмочный тест.
8. **Обновление не укладывалось в лимит REST.** Выяснилось, что RouterOS убивает скрипт, запущенный
   через REST API, **ровно через 60 секунд** (`Session closed`), а полный цикл на RB2011 занимает
   ~70 с. Обновление разделено на стадии `vpn-ips-update` (скачать/резолвить/застейджить),
   `vpn-ips-apply` (пересобрать списки сервисов) и `vpn-dst-build` (пересобрать `vpn-dst`) — каждый
   REST-вызов укладывается в лимит с запасом.
9. **`*.3ds.modirum.com` (ACS 3-D Secure от Modirum) не был в списках, а сам wildcard роутеру «не по
   зубам».** DoH-запросы показали: открытого wildcard в зоне нет (произвольное имя → NXDOMAIN,
   `3ds.modirum.com` → пустой ответ), реально существуют `acs.3ds.modirum.com` … `acs3.3ds.modirum.com`
   (`185.42.168.143-146`); напрямую (мимо туннеля) они не отвечают — `curl` с роутера на
   `https://acs.3ds.modirum.com/robots.txt` не проходит, а через туннель тот же запрос даёт `200`.
   Сделано: явные записи `acs[1-3].3ds.modirum.com` в `:local HOSTS` **плюс** поддержка wildcard-записей
   (формат `"<список>|*.<зона>"` — суффиксный добор из кэша DNS, без попыток `:resolve`) и лёгкий скрипт
   `vpn-host-sync` с планировщиком на каждые 5 минут, чтобы новое имя зоны попадало в туннель почти
   сразу, а не в 04:30. Добавлен девятый приёмочный тест
   (`https://acs.3ds.modirum.com/robots.txt`, ожидается `200`).
10. **`*.guitar-pro.eu` (CDN ассетов Guitar Pro) не ходил через туннель — добавлен по запросу владельца
    стенда.** Открытого wildcard в зоне тоже нет (`www` и произвольное имя → NXDOMAIN, apex → пустой
    ответ). Реальные имена найдены по Certificate Transparency (`player-assets`, `player-assets-staging`,
    `player-assets-dev`, `assets-wp`, `assets-ps`, `msb-assets`, `msb-assets-dev`, `msb-assets-staging`) и
    проверены DoH: все отдают **одну и ту же** пару anycast-адресов Cloudflare `104.21.77.55` /
    `172.67.204.213`. Прямой доступ при этом работает (корень отдаёт `404` — это альбом ассетов, а не
    сайт), то есть цель — предсказуемый маршрут через туннель, а не обход блокировки. Сделано: продакшн-
    имена в `:local HOSTS`, wildcard `"vpn-extra|*.guitar-pro.eu"` — и в `HOSTS` (ночной резолв), и в
    `:local WILD` у `vpn-host-sync` (частый добор), десятый приёмочный тест
    (`https://assets-wp.guitar-pro.eu/robots.txt`, `200`, тело `User-agent: *`). После `--update`:
    `vpn-extra = 8`, `vpn-dst = 176`, в логе `resolved player-assets.guitar-pro.eu -> 104.21.77.55` и
    `*.guitar-pro.eu is a wildcard - taken from the DNS cache`.

### Переписывание на Rust + Tokio (2026-11-29)

Инструмент переписан на Rust 1.80+ с асинхронным рантаймом **Tokio** (`Cargo.toml`, `src/`); это
единственная реализация в репозитории. Поведение на роутере не изменилось: те же
`assets/rsc/*.rsc` (встраиваются через `include_str!`), те же режимы, тот же порядок REST-вызовов,
те же тексты отчёта и коды возврата.

* HTTP — `reqwest` (rustls) с таймаутами по запросу: 30 с GET, 120 с заливка/запуск скрипта, 60 с
  DELETE; Basic auth; тело ошибки RouterOS сохраняется и печатается.
* Приёмочные проверки — асинхронные GET-запросы с `Connection: close`, без редиректов, с
  определением remote IP; попадание адреса в `vpn-dst` считается по префиксам (`src/net.rs`).
* `--dry-run` печатает строки `METHOD /path digest=<12 hex>` (SHA-256 реализован в
  `src/sha256.rs`, чтобы не тянуть зависимость) и считает запросы так же, как прежняя версия.
* Паритет проверялся на стенде против прежней сборки до её удаления из репозитория:
  `--print-rsc` и `--verify` совпадали побайтово (582 строки текстов скриптов, полный отчёт о
  состоянии), `--update --dry-run` — включая digest'ы, `--update` прошёл те же три стадии,
  `--test` — 11 из 11 PASS. Тесты: `cargo test` (39 тестов: разбор `.env` и `routing.yml`,
  подстановки в шаблоны, REST-клиент на локальном сервере-заглушке, `--dry-run`, отчёт,
  приёмочные проверки).
* До этого инструмент жил как bash-скрипт, затем как промежуточная переписанная версия; обе
  заменены Rust-реализацией (в репозитории осталась только она; история — в git).

### Последний приёмочный прогон (2026-11-14)

| # | URL | HTTP | Размер, B | Remote IP | В `vpn-dst` | Маркер |
|---|-----|------|-----------|-----------|-------------|--------|
| 1 | `https://www.youtube.com/` | 200 | 874 802 | 74.125.131.198 | да | ok |
| 2 | `https://redirector.googlevideo.com/report_mapping` | 200 | 641 049 | 74.125.131.198 | да | — |
| 3 | `https://www.instagram.com/` | 200 | 391 433 | 57.145.4.34 | да | ok |
| 4 | `https://static.cdninstagram.com/robots.txt` | 200 | 1 100 | 57.145.4.192 | да | — |
| 5 | `https://www.linkedin.com/legal/user-agreement` | 200 | 181 513 | 172.64.146.215 | да | ok |
| 6 | `https://telegram.org/` | 200 | 19 919 | 149.154.167.99 | да | ok |
| 7 | `https://t.me/telegram` | 200 | 11 140 | 149.154.167.99 | да | ok |
| 8 | `https://client.cardinaltrusted.com/` | 403 | 4 563 | 104.18.22.157 | да | — |
| 9 | `https://acs.3ds.modirum.com/robots.txt` | 200 | 26 | 185.42.168.143 | да | ok |
| 10 | `https://assets-wp.guitar-pro.eu/robots.txt` | 200 | 25 | 104.21.77.55 | да | ok |

Адреса Cloudflare-ресурсов от прогона к прогону разные (`104.18.x` / `172.64.x` / `104.21.x` /
`172.67.x`) — в `vpn-dst` попадают все, что вернул DNS по этому имени. Размеры страниц тоже плавают,
это нормально. У `client.cardinaltrusted.com` `403` — ожидаемый ответ: это API за Cloudflare, которая
не пускает запрос без браузерной сессии; тест проверяет туннель, а не код.

Показательная деталь (наблюдалось в прогоне 2026-10-08): `:resolve` вернул `104.18.23.157`, а тест
соединился с `104.18.22.157` — Cloudflare меняет порядок ответа, и соединение ушло бы напрямую, если бы
адрес не подхватил проход по кэшу DNS. В списке `vpn-extra` лежат оба адреса.

То же и у Guitar Pro: в прогоне выше тест попал на `104.21.77.55`, а в предыдущем — на `172.67.204.213`
(оба адреса пары в `vpn-extra`), при этом `:resolve` в логе обновления вернул `104.21.77.55` для
`player-assets` и `172.67.204.213` для остальных имён — поэтому пару нельзя «угадать» одним резолвом.

**`vpn-host-sync` проверен отдельно** (не только через тесты): из боевых списков был вручную удалён
`185.42.168.146` (acs3), после чего скрипт запущен одним REST-вызовом — он вернул адрес сам
(`vpn-host-sync: vpn-extra + 185.42.168.146 (acs3.3ds.modirum.com)`, `1 address(es) added`), а
следующий запуск с тем же содержимым кэша DNS промолчал (в логе ни строки) — то есть и добор, и
проверка дублей работают. Когда все адреса на месте, скрипт не пишет ничего.

Тот же опыт повторён для новой зоны: из `vpn-extra` и `vpn-dst` удалён `104.21.77.55`
(`player-assets.guitar-pro.eu`), запуск `vpn-host-sync` вернул его
(`vpn-host-sync: vpn-extra + 104.21.77.55 (player-assets.guitar-pro.eu)`, `1 address(es) added`),
повторный запуск промолчал. Деталь, которую стоит помнить: удалять надо **сразу после** обновления,
пока имя ещё лежит в кэше DNS — у Cloudflare-имён TTL 300 с, и после его истечения `vpn-host-sync`
вернуть адрес уже не сможет (нужен полный резолв: `--update` или ночной прогон). Именно это и
наблюдалось в первой попытке, сделанной через полчаса после обновления: скрипт корректно промолчал.

Итог: **11 из 11 PASSED**, код возврата `0`. Тогда же проверено: default-маршрут в таблице `vpn`
активен, на месте 1 правило mangle + 2 raw + 1 filter с тегом `vpn-tunnel:`, в main-таблице
0 маршрутов через 192.168.88.186, временных файлов на роутере нет, пять скриптов
(`vpn-setup` / `vpn-ips-update` / `vpn-ips-apply` / `vpn-dst-build` / `vpn-host-sync`), планировщик
(`start=04:30 interval=1d`) запускает три стадии обновления, второй планировщик
(`interval=5m`) — добор wildcard-имён, `vpn-dst = 201`, `vpn-x = 22`, `vpn-extra = 8`.
Ночной автономный прогон подтверждён логом роутера: `2026-10-08 04:30:31 … vpn-ips-update: done`.

