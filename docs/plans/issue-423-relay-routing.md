# Issue #423 — health-aware маршрутизация relay: план

> Статус: **только план, реализация в этот PR не входит**. Этот документ
> фиксирует архитектуру и решения владельца для
> [issue #423](https://github.com/bashrusakh/DeskForge/issues/423);
> реализация будет отдельными PR (см. «План поставки»).

## Зафиксированные решения владельца

| # | Решение |
|---|---|
| 1 | all-unhealthy → полный список + видимый флаг fallback в `rsc` (panic-fallback по grant-capable списку, `fallback=true`) |
| 2 | Регион — сразу с GeoLite2, без промежуточного этапа |
| 3 | D=2, то есть `fall=2` |
| 4 | Grant-capable выбор (решение (a)): для grant-bearing попыток выбор только из записей, реально owning `127.0.0.1:HBBR_PORT`; топологию «один HBBR на HBBS» не фиксируем, grant-транспорт сейчас не расширяем; распределение grant между HBBR-хостами — отдельный follow-up |
| 5 | HBBS — единственный селектор: клиент relay не выбирает, установленная сессия не переключается |
| 6 | mmdb предоставляет оператор; HBBS базу не скачивает |

## Краткая суть

Текущий relay-выбор в HBBS — глобальный round-robin с игнорированием IP
пары и health-check без hysteresis, метрик и явного panic-поведения.
Целевая архитектура: health-модель `Unknown/Healthy/Unhealthy`
(`fall=2`, `rise=1`, backoff) в одной owned health-задаче внутри HBBS,
две раздельные пробы (advertised endpoint и локальный grant-command-port),
детерминированный выбор пары через HRW внутри `eligible ∩ grant-capable`,
attempt-stable relay, advisory panic-fallback на grant-capable список
с флагом в `rsc`, плюс региональная маршрутизация на GeoLite2
с operator-overrides для координат relay.

## Архитектура

### Плоскости координации relay

| Плоскость | Компонент | Ответственность |
|---|---|---|
| Control | HBBS | admission, выбор relay, Attempt, grant push |
| Data | HBBR (процессы) | pairing по uuid+grant, форвардинг, caps |
| Config | API + native-команды + admin UI | configured-список, persistence, runtime |
| Client | native/web | использует выданный relay, переподключение |

### Владение состоянием

- Configured-список — HBBS: native `rs`, persisted в `server_cmd_state`,
  snapshot на старте, env-baseline, редактор admin UI.
- Health — модуль `relay_pool` + одна owned health-задача внутри HBBS.
  Не отдельный сервис: HBBS — единственный селектор, второй сервис был бы
  вторым источником правды и сетевой зависимостью, а HBBR-узлы не имеют
  общего канала.
- Регионы и координаты — HBBS geo-модуль (GeoLite2 mmdb + overrides).
- Grants — локальный HBBR (create-once, TTL 30 с).
- Session→relay — `Attempt` в HBBS (TTL 30 с).

### Обновление состояния, restart, reload

- Health-задача пишет pool под generation; io-loop при `rs` делает
  generation++ и reset (все Unknown, active=configured); selection читает
  снимок под коротким std-Mutex; `rsc`/`tg` читают состояние read-only.
- Restart: health не персистится (derived state), после старта все записи
  Unknown, active=configured, первый цикл проб — сразу.
- Config reload: API персистит `rs` до доставки, runtime применяет
  немедленно; при расхождении — повторить `rs` из CLI.
- Multi-process: HBBS — один процесс (API HA вне scope); HBBR может быть
  несколько, но grant-транспорт локален — grant доставляется только
  локальному HBBR на `127.0.0.1:HBBR_PORT`. Поэтому выбор для
  grant-bearing попыток ограничен grant-capable множеством (решение (a)),
  а распределение grant между HBBR-узлами остаётся отдельным follow-up.

## Sequence клиент→HBBS→HBBR

Поток для пары A–B:

- A→HBBS `PunchHoleRequest(B)` → admission + selection → `Attempt{R}`.
- B получает `PunchHole(R)`; A получает `PunchHoleResponse(R, pk)`.
- При неудаче punch: A→HBBS `RequestRelay(uuid, token)` → re-admission
  (Relay) + share + grant push на локальный `127.0.0.1:HBBR_PORT`
  + forward B `RequestRelay(R)` → `RelayResponse` → обе ноги идут
  к HBBR с uuid → pairing по `uuid+grant` у HBBR.

| Фаза | Записано | Меняется? | Конец |
|---|---|---|---|
| Punch | `Attempt{relay=R}` | relay фиксирован | TTL 30 с |
| RequestRelay | тот же Attempt (R) | нет | TTL 30 с |
| RelayResponse | авторизация по Attempt | нет | grant consumed |
| HBBR pair | grant + две ноги | нет переключения | disconnect |

Отказы:

- Target не admitted → silent drop.
- Admission deny → `RelayResponse.refuse_reason` (RequestRelay) или
  `PunchHoleResponse.other_failure` (punch-initiated).
- Share unattributable → отказ только при cap.
- Grant push fail → fail closed.
- HBBR deny → закрытие, повтор цикла (web deadline 15 с), новый uuid,
  HBBS выбирает заново.

### Клиент relay не выбирает

- HBBS перезаписывает `relay_server` для target (`rendezvous_server.rs:1769`)
  и решает при punch (`rendezvous_server.rs:3149-3152`). Client-suggested
  relay не учитывается.
- Overrides клиента — только политика (`force_relay`, `aur` и т. п.),
  не конкретный узел.
- Native-клиент имеет собственный hint (`Config::get_option("relay-server")`,
  `rendezvous_mediator.rs:828-836`; `request_relay` в `client.rs:841-900`),
  web следует `RelayResponse.relay_server` (`connection.ts:410-412`).
  Поэтому HBBS обязан: перезаписывать `relay_server` и в
  `PunchHoleResponse`/`LocalAddr`, а для `RequestRelay` переиспользовать
  relay из Attempt, чтобы hint native-клиента и grant-назначение совпадали.
- Установленная пара не переключается: pairing выполняет HBBR, HBBS
  вне data path.

## Здоровье (health)

Состояния: `Unknown` / `Healthy` / `Unhealthy`.

```text
[Unknown] --ok--> [Healthy] <--ok (rise=1)-- [Unhealthy]
    |                |                          ^
    | fail           | 2 подряд fail            | 2 подряд fail
    +--(<2)----------+--------------------------+
    +--(>=2)-------------------------------> [Unhealthy]
любое --rs change--> [Unknown] (generation++, active=configured)

Selection: eligible = not Unhealthy; grant_capable = owns 127.0.0.1:HBBR_PORT
  eligible ∩ grant_capable != {} -> выбрать оттуда            (fallback=false)
  иначе grant_capable != {}      -> выбрать оттуда, флаг      (fallback=true)
  иначе                          -> fail closed как сейчас
```

- `fall=2` (D=2 — решено владельцем), `rise=1`.
- Backoff 3→30 с — только при наличии eligible и не в panic-режиме.
- Panic mode при all-unhealthy: выбор из grant-capable списка
  с `fallback=true` в `rsc`; warn при входе в panic, info при выходе.
  Если grant-capable список пуст — fail closed, как сейчас.
- Две пробы:
  - advertised endpoint — server-side helper `lookup_host` +
    `TcpStream::connect` с классификацией ошибок dns/connect;
  - отдельная проба локального grant command port
    (`127.0.0.1:HBBR_PORT`).
- Бюджет проб: interval 3 с, timeout 1.5 с на запись суммарно (DNS+адреса),
  concurrency 8, общий deadline, `MissedTickBehavior::Delay`.
- SLO demote ≈ `D × max(I, ceil(N/C)×T)`.
- Смена `rs` — generation++ и сброс всех записей в Unknown.
- Owned health-задача: `JoinHandle`, abort; в release при `panic=abort`
  процесс перезапускает s6 (supervisor).

## Выбор relay

- HRW (highest random weight) по каноническому ключу пары IP: нормализация
  IPv4-mapped адресов, канонический порядок пары, stable hash, tie-break
  по индексу в configured-списке.
- Множество выбора — `eligible ∩ grant-capable`; `eligible` — записи
  не в состоянии Unhealthy.
- Single relay (единственная запись) выбирается безусловно.
- LAN-путь — вне health.
- Advertised entry не переписывается.
- Relay из Attempt неизменен на протяжении punch → RequestRelay.

## Регион и GeoLite2

- Оператор предоставляет `GeoLite2-City.mmdb` по пути `RELAY_GEO_DB`;
  HBBS базу не скачивает (аккаунт/ключ MaxMind, лимит скачиваний —
  30 в сутки).
- Лицензия MaxMind: атрибуция MaxMind, внутреннее использование, удаление
  старых баз в течение 30 дней; mmdb не помещается в образ и не коммитится
  в репозиторий; в тестах — synthetic mmdb через абстракцию lookup.
- Peer-координаты — lookup IP в mmdb.
- Relay-координаты: operator overrides JSON (entry-keyed) — основной
  источник; fallback — mmdb по resolved advertised host.
- Scoring: `score(r)=haversine(a,r)+haversine(b,r)`,
  `tol=max(TOL_KM, accuracy_radius(a), accuracy_radius(b))`,
  `preferred={score ≤ best+tol}`, внутри preferred-пояса — HRW.
- Регион применяется только при известных регионах обоих пиров:
  unknown у одного из пиров (LAN/private IP/нет базы) → регион не применяется.
- Relay без координат исключается из preferred, но остаётся eligible
  fallback.
- `rg` перезагружает geo-состояние атомарно и при ошибке сохраняет
  предыдущее валидное состояние.
- Невалидный явный файл при старте → fail-fast; документированный
  recovery — снять или исправить `RELAY_GEO_DB`. Отсутствие базы →
  регион выключен.
- Приватность логов: новые geo-логи содержат только relay entry,
  match/no-match и bucket; peer IP и координаты не логируются.

## Примеры успешных решений

| Система | Что делает | Что берём в DeskForge |
|---|---|---|
| Tailscale DERP | client latency-probes, bounded top-3+home, hysteresis 10 мс/2/3, sticky home region, старая карта при сбое | hysteresis, sticky, bounded probe plan |
| Envoy | passive+active checks, ejection backoff, `max_ejection_percent`, panic threshold | `fall`/`rise`, backoff, явный panic-режим |
| AWS Global Accelerator | endpoint health, при отсутствии healthy — на все endpoints, established connections живут до idle timeout | fail-open (выбран a), стабильность сессии |
| Cloudflare | geo steering: регион = ответивший PoP, упорядоченные fallback pools, default pool | упорядоченный fallback, default при unknown |
| Jitsi JVB | region groups, каскад регион→группа→любой→least-loaded | tolerance-пояс, каскад |
| LiveKit | статические lat/lon, haversine, advisory load-fallback, свежесть stats 5 с | sum-distance, advisory fallback, статические координаты |
| Kubernetes Service | readiness убирает endpoint для новых соединений, affinity опционален, topology hints | health только для новых подключений |
| RustDesk Pro | relay list, online-check, GeoLite2 City, geo overrides, reload | та же admin-поверхность и источник; проприетарный алгоритм не выдумываем |
| HRW / Maglev | консистентный stateless выбор, minimal churn vs баланс | HRW с каноническим хешом и tie-break |

## Инварианты

- HBBS — единственный селектор.
- Advertised entry не переписывается.
- Channel share не меняется.
- Grant path не меняется.
- Установленная сессия не рвётся.
- Пустой configured → пустой выбор.
- Single relay всегда выбирается.
- LAN-путь вне health.
- Overrides сохраняются.
- Fail-closed сохраняется.
- Bounded resources.
- Нет peer IP/секретов в метриках/логах.
- Один владелец конфигурации.
- Grant-bearing выбор только из grant-capable.
- Relay из Attempt неизменен.
- Регион не меняет share/grant.

## Наблюдаемость

- `rsc` — аддитивно: блок selection и per-relay health
  (`state`/`failures`/`last_probe_ms`/`last_error`/`grant_capable`/`region`),
  флаг `fallback` при panic-выборе.
- `tg` — side-effect free (только чтение состояния).
- Метрики — только агрегаты (configured, healthy, probe_total,
  probe_failures_total, transitions_total, selection_fallback_total),
  без peer IP и секретов; per-relay детали — только в `rsc`.
- Admin UI — read-only статус relay (badge + текст, не только цвет);
  реализация UI — в PR1, в этот docs-PR не входит.

## План поставки

Объём: health-модель, bounded probes, детерминированный выбор,
IPv4/IPv6/DNS/port, наблюдаемость, регион, docs, тесты.
Вне scope: native-протокол, параллельный реестр, обязательный
сервис/geo-база/agent/LB, load/RTT-selection, лицензирование, API HA,
формула channel-share, grant-транспорт между узлами (follow-up по
решению (a)), #422, #614.

- **PR1 core**: `relay_pool`, owned health-задача внутри HBBS, две пробы,
  grant-capable выбор, attempt-stable relay, перезапись `relay_server`
  в ответах, HRW, panic-режим, `rsc`/`tg`/метрики, admin UI read-only
  статус, docs, тесты.
- **PR2 регион**: GeoLite2 (`RELAY_GEO_DB`), operator overrides,
  `rg` + Go-грамматика команды, scoring `score(r)`, docs с EULA-процедурой.
- **Follow-up**: распределение grant между HBBR-хостами.

Миграций БД нет (health — runtime-only, mmdb/overrides — файлы).
Откат: revert образа; для региона — убрать mmdb и ENV.

Тесты (компактно, по синтезу):

- Unit: state machine здоровья, HRW, регион (injected time).
- Integration: single/multi/none relay, recovery, смена конфига,
  attempt-stability, DNS, IPv6, overrides, WS, share, abort,
  health-переход между punch и RequestRelay, non-disruption
  установленной сессии, generation race.
- Go: tolerance, грамматика `rg`.
- Admin UI: health/region статусы + визуальные базлайны.
- Native/web compatibility; docker smoke с вычисляемыми ожиданиями;
  битый mmdb (fail-fast при старте, сохранение предыдущего состояния при `rg`).

## Disposition ревью

Вердикт независимого ревью архитектурного черновика — **rework**;
блокеры подтверждены по коду и приняты:

- **B1**: grant доставляется только локальному HBBR — принято,
  закрыто решением (a) и grant-capable выбором.
- **B2**: native-клиент на `RequestRelay` использует свой hint, а не
  свежий выбор HBBS — принято, закрыто переиспользованием relay
  из Attempt (attempt-stable relay).
- **M1** (перезапись `PunchHoleResponse`/`LocalAddr`) и **M2**
  (вторая проба grant-пути) — учтены в этом плане; заодно приняты
  M3–M8, m1–m7, m9; m8 — частично (overrides entry-keyed и агрегатные
  метрики, но generation оставлен явным ради тестируемости и ясности).

После правок B1/B2/M1/M2 требуется targeted re-review архитектуры
перед реализацией; в этот docs-PR re-review не входит.

## Оставшиеся открытые вопросы

Рекомендации ниже — предложения плана, решения владельца по ним ещё
не зафиксированы.

1. Источник relay-координат. Рекомендация: operator overrides JSON
   (entry-keyed), а не native-команда в admin UI (persisted, есть
   downgrade-риск).
2. ENV для overrides. Рекомендация: отдельный `RELAY_GEO_OVERRIDES`,
   а не фиксированный путь в data-dir.
3. Tolerance. Рекомендация: 500 км + accuracy radius обоих пиров
   (`TOL_KM` с учётом accuracy radius); нужен ли относительный порог
   (как у Tailscale) — открытый подвопрос.
4. Подтвердить параметры hysteresis и backoff. Рекомендация: `rise=1`
   и backoff cap 30 с; `fall=2` (D=2) уже решён владельцем.
5. Единственный relay. Рекомендация: пробовать ради наблюдаемости,
   а не пропускать пробы при `len ≤ 1`.
6. `rs` без аргумента. Рекомендация: active (текущее поведение),
   а не configured.
7. Дубликаты relay entries. Рекомендация: сохранить отказ
   в share-атрибуции и не запрещать дубликаты валидацией.
8. Идентичность для детерминированного выбора и гео. Рекомендация:
   HRW-ключ — пара IP (не target ID), и гео по реальному IP клиента
   с учётом trusted-proxies (не адрес сокета).
