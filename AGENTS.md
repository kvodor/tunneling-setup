# AGENTS.md — памятка для AI-агентов и разработчиков

Проект: настройка MikroTik (192.168.88.1, RouterOS 7.24.x) так, чтобы трафик YouTube / Instagram /
LinkedIn / Telegram, client.cardinaltrusted.com, `*.3ds.modirum.com` и `*.guitar-pro.eu` шёл через
RaspberryPi (192.168.88.186) → OpenConnect-туннель до VPS.
Полный источник истины для человека — **[README.md](README.md)**; этот файл — короткая выжимка,
чтобы не наступить на грабли и ничего не сломать.

## Что здесь есть

| Файл | Роль |
|------|------|
| `cmd/mikrotik-routing/` | точка входа: режимы, `--dry-run`, справка, коды возврата |
| `internal/config/` | чтение `.env` (CR-strip, значения по умолчанию), фиксированные имена объектов |
| `internal/ros/` | REST-клиент: Basic auth, таймауты, `PUT`/`PATCH`/`POST /system/script/run`/`DELETE` |
| `internal/rsc/` | RouterOS-скрипты `vpn-setup` / `vpn-ips-update` / `vpn-ips-apply` / `vpn-host-sync` / `vpn-cleanup` (`go:embed`) и подстановка параметров `.env` |
| `internal/report/` | отчёт `--verify`/`--update` (таблица, маршрут, правила, скрипты, списки, лог) |
| `internal/modes/` | режимы: `--setup`, `--update`, `--verify`, `--test`, `--cleanup`, `--print-rsc` |
| `internal/routing/` | загрузка и валидация `routing.yml`, производные значения (списки, источники, хосты, wildcard) |
| `routing.yml`, `routing.example.yml` | конфигурация маршрутизации (без секретов) и её шаблон |
| `vendor/` | зависимости (`gopkg.in/yaml.v3`), зафиксированы для сборки без сети |
| `.env` | секреты и параметры стенда (**не в git**), шаблон — `.env.example` |
| `auto_update_mikrotik_ips.sh`, `test-connectivity.sh` | тонкие обёртки над бинарём (`--update` / `--verify` / `--test`) |
| `README.md` | полная документация: схема, команды, тесты, диагностика, история |
| `SCRIPT-FLOW.md` | диаграммы Mermaid: поток выполнения (режимы, `vpn-setup`, две стадии обновления списков, `vpn-host-sync`, тесты, `cleanup`) |

## Обязательная проверка перед сдачей задачи

```bash
wsl.exe -e bash -c "cd /mnt/e/Code/setup-wg-tunnel && go vet ./... && go test ./..."                          # unit-тесты: без сети и без роутера
wsl.exe -e bash -c "cd /mnt/e/Code/setup-wg-tunnel && go build -o mikrotik-routing ./cmd/mikrotik-routing"   # сборка
wsl.exe -e bash -c "cd /mnt/e/Code/setup-wg-tunnel && ./mikrotik-routing --verify"                           # состояние, ничего не меняет
wsl.exe -e bash -c "cd /mnt/e/Code/setup-wg-tunnel && ./mikrotik-routing --test"                             # 10 https-проверок, ожидается exit 0
```

Ожидаемый результат:

* `--verify`: строка `env file: ...`, таблица `vpn` с `fib`, default `0.0.0.0/0 via 192.168.88.186
  active=true`, 1 mangle + 2 raw + 1 filter с тегом `vpn-tunnel:`, 0 маршрутов через 192.168.88.186
  в main, `vpn-dst` ~180 записей (`vpn-extra` 8 — два anycast-адреса `client.cardinaltrusted.com`,
  четыре ACS-адреса Modirum и два anycast-адреса CDN Guitar Pro), четыре скрипта `vpn-setup` /
  `vpn-ips-update` / `vpn-ips-apply` / `vpn-host-sync`, два планировщика: `vpn-ips-update` (запускает обе
  стадии обновления, `start=04:30:00 interval=1d`) и `vpn-host-sync` (`interval=5m`, добор wildcard-имён),
  на роутере нет файлов `vpn-*`.
* `--test`: 10 из 10 `PASS` (для `client.cardinaltrusted.com` ожидаемый код `403` — так Cloudflare
  отвечает на простой GET; для `acs.3ds.modirum.com` тест идёт на `/robots.txt` и ожидает `200`,
  потому что «корень» ACS сбрасывает простой GET в `000`; для Guitar Pro — тоже `/robots.txt`
  (`assets-wp.guitar-pro.eu`), потому что корень CDN отдаёт `404`; у LinkedIn тест идёт на
  `/legal/user-agreement`, потому что корень `www.linkedin.com` отдаёт curl'у Cloudflare-challenge
  `403`/`Just a moment...`); remote IP каждого ответа обязан
  попадать в `vpn-dst` — это и есть доказательство, что трафик идёт через туннель, а не напрямую.

## Жёсткие правила

1. **Секретов в коде и документации нет.** Доступы живут только в `.env`
   (`MT_HOST`/`MT_USER`/`MT_PASS`, `RPI_*`, `VPS_*`); значений по умолчанию для логина/пароля в
   коде нет — при пустых `MT_USER`/`MT_PASS` режимы работы с роутером выходят с ошибкой
   `RouterOS credentials are not set` (код 2). В выводе пароль маскирован (`password ***`).
2. **Идемпотентность.** Конфигурация на роутере ставится RouterOS-скриптом, который сначала снимает
   свои прошлые объекты: всё создаваемое помечается комментарием с тегом `vpn-tunnel:`, записи
   списков — `AUTO:<list>`. Ручные правила и записи не трогаются.
3. **Тексты RouterOS-скриптов правятся только в `internal/rsc/*.rsc`** — это единственное место;
   на роутере они перезаливаются при каждом `--setup`/`--update`, ручная правка там теряется.
4. **Запуск и тесты — только с рабочей машины (192.168.88.28, WSL).** С роутера, RaspberryPi и VPS
   тесты бессмысленны: там своя маршрутизация.
5. **Команды — через `wsl.exe -e bash -c "…"`, сложные — файлом.** PowerShell съедает `$` и
   кавычки, поэтому многострочное/сложное писать в файл и запускать файл. Долгие прогоны
   (`--setup`, `--update`) — в фоне с выводом в файл (`> /tmp/setup.out 2>&1`).
6. **`--setup` и `--cleanup` меняют боевое состояние:** полный `--setup` очищает управляемые списки,
   `--cleanup` удаляет правила, списки, таблицу `vpn`, оба планировщика и RouterOS-скрипты. Не запускать
   их «просто так» — сначала спросить (восстановление: обычный `--setup` заново наполняет списки).
   Перед боевым прогоном — `./mikrotik-routing --setup --dry-run`: план должен совпасть с приёмочным
   (для `--setup` — 11 запросов, для `--update` — 6, для `--cleanup` — 6 или 7: зависит от того,
   лежит ли уже `vpn-cleanup` на роутере), и только тогда применять
   (RB2011 плохо переносит два полных прогона подряд — роутер может перестать отвечать). Приёмочные
   тесты сразу после `--setup` на загруженном роутере могут дать ложные `FAIL` — `--test` прогонять
   отдельно, когда роутер успокоится.
7. **Переносы строк новых файлов — LF, UTF-8 без BOM** (Windows-редактор легко пишет CRLF — проверять
   `file <файл>`; `.env` и `.rsc` читаются с защитой от `\r`, а `.sh`-обёртки — нет).
8. **Параметры стенда меняются только в `.env`** — имена объектов (`vpn-setup`, `vpn-ips-update`,
   списки `vpn-*`, тег `vpn-tunnel:`) фиксированы в коде.

## Ключевые технические факты

* **Транспорт** — RouterOS REST API (`internal/ros`: Basic auth на `http://$MT_HOST/rest/...`):
  создание `PUT`, правка `PATCH`, запуск `POST /system/script/run`, удаление `DELETE`. ssh/sshpass не нужны.
* **Ошибки RouterOS-скрипта через API возвращаются в теле HTTP-ответа**, а не в `/log` роутера.
  Скрипт печатает `RouterOS script '<name>' failed: {...}` — читать надо именно это.
* В RouterOS 7.23 у `/routing rule` **нет** `dst-address-list`, поэтому схема: mangle `mark-routing`
  → `/routing table vpn` → синтетический default `via 192.168.88.186`.
* `fib` — это **флаг**: `/routing table add name=vpn fib`. Запись `fib=yes` даёт
  `expected end of command`.
* Асимметричный путь (запрос через туннель, ответ от RaspberryPi напрямую) требует `raw notrack`
  в обе стороны + `filter accept connection-state=established,related,untracked`; fasttrack к
  notrack-трафику не применяется.
* Обновление списков идёт **через staging-список** `vpn-stage`: упавшая загрузка не обнуляет рабочие списки.
* LinkedIn и `client.cardinaltrusted.com` отдаются через Cloudflare-anycast (104.18.x / 172.64.x),
  этих адресов нет ни в одном ASN-листе, поэтому имена дополнительно резолвятся на роутере
  (`:local HOSTS`, формат `"<список>|<имя>"`; `:resolve` — 3 попытки с паузой 2 с).
* **Wildcard-записи `"<список>|*.<зона>"`** (сейчас `vpn-extra|*.3ds.modirum.com` и
  `vpn-extra|*.guitar-pro.eu`): `:resolve` на таком шаблоне всегда падает, поэтому такие записи
  пропускаются в цикле резолва и набираются только из кэша DNS по **суффиксу** (`.3ds.modirum.com`,
  сравнение хвоста через `:pick` — `ends-with` в RouterOS нет).
* **Зоны за Cloudflare без wildcard в DNS** (`3ds.modirum.com`, `guitar-pro.eu`): реальные имена
  находятся по Certificate Transparency (certspotter `?expand=dns_names`) и проверяются DoH-запросами,
  а не угадываются. У `guitar-pro.eu` все имена (`player-assets*`, `assets-wp`, `assets-ps`,
  `msb-assets*`) отдают одну пару anycast `104.21.77.55` / `172.67.204.213`, поэтому достаточно
  продакшн-имён в `HOSTS` — остальные покрываются теми же адресами.
  Следствия: (а) пока клиент LAN не спросил имя зоны, адресов у записи нет; (б) если запись имени уже
  вытеснена из кэша (у Cloudflare TTL 300 с), удалённый адрес вернёт только полный резолв (`--update` /
  ночной прогон), а не `vpn-host-sync`; (в) новую wildcard-запись
  надо дублировать в `:local WILD` в `vpn-host-sync.rsc`, иначе её подхватит только ночное обновление.
* **`vpn-host-sync`** (`interval=5m`, `SYNC_INTERVAL` в `.env`) — лёгкий добор wildcard-имён из кэша DNS
  между ночными обновлениями: только `add`, без чистки; если добавлять нечего — молчит. Чистка
  устаревших адресов остаётся за `vpn-ips-apply`, который пересобирает списки целиком.
* **RouterOS не понимает `#`-комментарий в конце строки кода** — только отдельной строкой, иначе
  `expected end of command (line N column M)` и REST-запуск скрипта падает целиком.
* **`/32` в address-list хранится без маски:** `address=1.2.3.4/32` нормализуется в `1.2.3.4`, поэтому
  `find where list=X and address=1.2.3.4/32` запись не находит — проверки существования надо делать по
  адресу без маски (или пробовать оба варианта, как в `vpn-host-sync`).
* **REST-запуск скрипта обрывается на 60-й секунде.** `POST /system/script/run` держит соединение до
  конца скрипта, но ровно через 60 с отвечает `{"detail":"Session closed","error":400}` и **убивает
  скрипт** на середине. Поэтому обновление разделено на две стадии (`vpn-ips-update` стейджит,
  `vpn-ips-apply` применяет) и `--update` делает два REST-вызова; у планировщика такого лимита нет.
* `:resolve` отдаёт только **первую** A-запись, а у Cloudflare-имён их две и порядок ответа меняется
  от запроса к запросу. Поэтому после резолва скрипт один раз перебирает **A-записи** кэша DNS
  (`find where type="A"`; фильтр по `name` в этом меню молча игнорируется) и стейджит все адреса
  имени, включая CNAME-цель `<хост>.cdn.cloudflare.net`.
* `PATCH /system/script` может отдать кэшированный `source`, а первый `POST /system/script/run`
  после записи — `404`; у скрипта есть повторная попытка по имени (в выводе `first start failed, retry succeeded`).
* Параметры из `.env` подставляются в тексты встроенных RouterOS-скриптов при каждом запуске
  (`internal/rsc`, эквивалент прежнего `sync_params`) — дублировать их в `.rsc` не нужно.
* `--print-rsc` печатает готовые тексты `vpn-setup` / `vpn-ips-update` / `vpn-ips-apply` / `vpn-host-sync`
  (роутер не затрагивается) — удобно для проверки правок без риска:
  `ENV_FILE=<тестовый .env> ./mikrotik-routing --print-rsc`.
* **Тексты RouterOS-скриптов живут в одном месте** — `internal/rsc/*.rsc`; они встраиваются в бинарь
  при сборке, поэтому после правки нужна пересборка (`go build -o mikrotik-routing ./cmd/mikrotik-routing`).

## Частые задачи

* **Новый сервис / источник IP-листов:** править встроенный `vpn-ips-update` (`:local SRCS`), при новом
  списке — `:local LISTS` в `vpn-setup` и цикл разбора; для доменов — `:local HOSTS` (пара
  `"<список>|<имя>"`; сейчас в `vpn-extra` живут `client.cardinaltrusted.com`,
  `acs[1-3].3ds.modirum.com` и `player-assets` / `assets-wp` / `assets-ps` / `msb-assets`
  `.guitar-pro.eu`),
  для целой зоны — wildcard-пара `"<список>|*.<зона>"` **плюс** та же пара в `:local WILD` в
  `vpn-host-sync` (пошагово в README, раздел «Как добавить ресурс или свой IP»).
* **Сменить время обновления:** `SCHED_TIME` в `.env` → полный `--setup`.
* **Сменить частоту добора wildcard-имён:** `SYNC_INTERVAL` в `.env` (по умолчанию `5m`) → `--setup`.
* **Постоянный собственный IP:** отдельный список + свои mangle/raw-правила (рецепт в README) — тогда
  ни `--setup`, ни `--cleanup` его не удалят.
* **Отладка:** `--verify` (состояние роутера), `--print-rsc` (тексты скриптов), `--update` (обновить
  списки сейчас, без пересборки конфигурации), хвост лога `vpn-*` — в выводе `--verify`.

## Definition of Done

1. `go vet ./... && go test ./...` — зелёные; в новых файлах LF/UTF-8 без BOM.
2. `--verify` — состояние совпадает с описанным в README.
3. `--test` — 10 из 10 `PASS`, exit 0.
4. README обновлён, секретов вне `.env` нет; отдельные файлы состояния (`current-state`-подобные)
   не заводить — состояние и история живут в README.
