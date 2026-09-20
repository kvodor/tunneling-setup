# AGENTS.md — памятка для AI-агентов и разработчиков

Проект: настройка MikroTik (192.168.88.1, RouterOS 7.23.x) так, чтобы трафик YouTube / Instagram /
LinkedIn / Telegram шёл через RaspberryPi (192.168.88.186) → OpenConnect-туннель до VPS.
Полный источник истины для человека — **[README.md](README.md)**; этот файл — короткая выжимка,
чтобы не наступить на грабли и ничего не сломать.

## Что здесь есть

| Файл | Роль |
|------|------|
| `setup-mikrotik-routing.sh` | вся логика: RouterOS REST-транспорт, чтение `.env`, встроенные RouterOS-скрипты `vpn-setup`, `vpn-ips-update`, `vpn-cleanup` |
| `.env` | секреты и параметры стенда (**не в git**), шаблон — `.env.example` |
| `auto_update_mikrotik_ips.sh`, `test-connectivity.sh` | тонкие обёртки над главным скриптом (`--update` / `--verify` / `--test`) |
| `README.md` | полная документация: схема, команды, тесты, диагностика, история |

## Обязательная проверка перед сдачей задачи

```bash
wsl.exe -e bash -c "cd /mnt/e/Code/setup-wg-tunnel && bash -n setup-mikrotik-routing.sh"          # синтаксис
wsl.exe -e bash -c "cd /mnt/e/Code/setup-wg-tunnel && bash setup-mikrotik-routing.sh --verify"     # состояние, ничего не меняет
wsl.exe -e bash -c "cd /mnt/e/Code/setup-wg-tunnel && bash setup-mikrotik-routing.sh --test"       # 7 curl-тестов, ожидается exit 0
```

Ожидаемый результат:

* `--verify`: строка `env file: ...`, таблица `vpn` с `fib`, default `0.0.0.0/0 via 192.168.88.186
  active=true`, 1 mangle + 2 raw + 1 filter с тегом `vpn-tunnel:`, 0 маршрутов через 192.168.88.186
  в main, `vpn-dst` ~170 записей, планировщик `start=04:30:00 interval=1d`, на роутере нет файлов `vpn-*`.
* `--test`: 7 из 7 `PASS`; remote IP каждого ответа обязан попадать в `vpn-dst` — это и есть
  доказательство, что трафик идёт через туннель, а не напрямую.

## Жёсткие правила

1. **Секретов в коде и документации нет.** Доступы живут только в `.env`
   (`MT_HOST`/`MT_USER`/`MT_PASS`, `RPI_*`, `VPS_*`); значений по умолчанию для логина/пароля в
   скрипте нет — при пустых `MT_USER`/`MT_PASS` режимы работы с роутером выходят с ошибкой
   `RouterOS credentials are not set` (код 2). В выводе пароль маскирован (`password ***`).
2. **Идемпотентность.** Конфигурация на роутере ставится RouterOS-скриптом, который сначала снимает
   свои прошлые объекты: всё создаваемое помечается комментарием с тегом `vpn-tunnel:`, записи
   списков — `AUTO:<list>`. Ручные правила и записи не трогаются.
3. **Не редактировать `.sh` во время выполнения** — bash читает файл по ходу, прогон падает
   с `syntax error` в конце. Только после завершения процесса.
4. **Запуск и тесты — только с рабочей машины (192.168.88.28, WSL).** С роутера, RaspberryPi и VPS
   тесты бессмысленны: там своя маршрутизация.
5. **bash — файлом, не строкой через PowerShell.** PowerShell съедает `$`, кавычки и `\r`
   (`$'\r'` превращается в `'r'`). Вызывать только как
   `wsl.exe -e bash -c "cd /mnt/e/Code/setup-wg-tunnel && bash setup-mikrotik-routing.sh --verify"`,
   а для сложных скриптов — писать файл и запускать файл.
6. **`--setup` и `--cleanup` меняют боевое состояние:** полный `--setup` очищает управляемые списки,
   `--cleanup` удаляет правила, списки, таблицу `vpn`, планировщик и RouterOS-скрипты. Не запускать
   их «просто так» — сначала спросить (восстановление: обычный `--setup` заново наполняет списки).
7. **Переносы строк новых файлов — LF, UTF-8 без BOM** (Windows-редактор легко пишет CRLF — проверять
   `file <файл>`; `.env` скрипт читает с защитой от `\r`, а `.sh` — нет).
8. **Параметры стенда меняются только в `.env`** — имена объектов (`vpn-setup`, `vpn-ips-update`,
   списки `vpn-*`, тег `vpn-tunnel:`) фиксированы в коде.

## Ключевые технические факты

* **Транспорт** — RouterOS REST API (`curl -u "$MT_USER:$MT_PASS" "http://$MT_HOST/rest/..."`):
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
* LinkedIn отдаётся через Cloudflare-anycast (104.18.x / 172.64.x), этих адресов нет в AS14413,
  поэтому имена дополнительно резолвятся на роутере (`:resolve`, 3 попытки с паузой 2 с).
* `PATCH /system/script` может отдать кэшированный `source`, а первый `POST /system/script/run`
  после записи — `404`; у скрипта есть повторная попытка по имени (в выводе `first start failed, retry succeeded`).
* Параметры из `.env` подставляются в тексты встроенных RouterOS-скриптов функцией `sync_params`
  при каждом запуске — дублировать их в `.rsc` не нужно.
* `--print-rsc` печатает готовые тексты `vpn-setup` / `vpn-ips-update` (роутер не затрагивается) —
  удобно для проверки правок `sync_params` без риска: `ENV_FILE=<тестовый .env> ... --print-rsc`.

## Частые задачи

* **Новый сервис / источник IP-листов:** править встроенный `vpn-ips-update` (`:local SRCS`), при новом
  списке — `:local LISTS` в `vpn-setup` и цикл разбора; для доменов — `:local LIHOSTS`
  (пошагово в README, раздел «Как добавить ресурс или свой IP»).
* **Сменить время обновления:** `SCHED_TIME` в `.env` → полный `--setup`.
* **Постоянный собственный IP:** отдельный список + свои mangle/raw-правила (рецепт в README) — тогда
  ни `--setup`, ни `--cleanup` его не удалят.
* **Отладка:** `--verify` (состояние роутера), `--print-rsc` (тексты скриптов), `--update` (обновить
  списки сейчас, без пересборки конфигурации), хвост лога `vpn-*` — в выводе `--verify`.

## Definition of Done

1. `bash -n setup-mikrotik-routing.sh` — без ошибок; в новых файлах LF/UTF-8 без BOM.
2. `--verify` — состояние совпадает с описанным в README.
3. `--test` — 7 из 7 `PASS`, exit 0.
4. README обновлён, секретов вне `.env` нет; отдельные файлы состояния (`current-state`-подобные)
   не заводить — состояние и история живут в README.
