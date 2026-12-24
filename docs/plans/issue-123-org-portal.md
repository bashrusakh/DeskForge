# Issue #123 — портал организации (DeskForge): план v3

> Статус: план на ревью, реализация не начата. Полный архитектурный анализ — ниже; краткое описание этапов, вердикт ревью и открытые вопросы владельцу с рекомендациями — в описании PR.

## Зафиксированные решения владельца

- **v1 — одна организация на аккаунт** (`users.organization_id`; multi-org membership отложен до поздних этапов).
- **Customer admin = `org_admin`** (не глобальный admin): администратор клиента управляет только своей организацией, без доступа к серверу и глобальным настройкам.
- **MFA для `org_admin` — вторым этапом** (hardening, этап 6), не в v1.
- **Портал = та же админка с org-измерением** (тот же Vue SPA и тот же Gin API; `Scope` берётся из принципала в БД), не второй продукт и не копии таблиц `org_*`.

---

# Org-портал DeskForge: архитектурный анализ и план v3 (автор - planning subagent)

## Короткий вывод
- Портал = та же админка (тот же SPA, API, сервисы, модели) + измерение «организация». Не второй продукт, не org_*-копии таблиц.
- Org-граница держится на users + peers + groups: подключения/аудиты - производные устройств, адресные книги - от пользователей.
- v2 был «только пользователи» из-за bullet'ов issue, а не из-за модели; это законный узкий v1, но неполный.
- Изоляция живёт в service/query-слое (явный Scope); route_names - только меню.
- Самые опасные скрытые глобальные пути: DefaultGroupId() -> org 1, native-директория по группе, peer/simpleData, device-token CLI/deploy, OAuth/LDAP/register, LDAP GroupId = 1.

## A. Архитектура org-портала
### A.1 Принцип: одна админка, org-контекст как измерение
Issue требует shared backend/authorization. Сейчас один Gin API и один Vue SPA; авторизация серверная (RequireRoles, guard-хелперы), меню - проекция через RouteNamesForRole/filterRoute. Организация - scope-измерение на существующих сущностях, а не параллельная модель: одна новая корневая таблица organizations; organization_id у принадлежащих org строк; никаких org_users/org_peers/org_address_books.
Три границы: идентичность (глобально: users, user_tokens, user_thirds), ресурсы организации (organization_id на владельце), конфигурация/лицензия установки (глобально, singleton).
UI: тот же build/layout/Element Plus/i18n. RouteNamesForPrincipal(globalRole, orgRole) вместо второй системы прав. Org route names: OrgHome, OrgUsers, OrgUserAdd/Edit, OrgLicense, OrgAudit, OrgDevices, OrgDeviceGroups. DashboardHome остаётся глобальным. Org switcher только для глобального админа (шапка), org-контекст в Pinia, выбранная org в URL для deep link, очистка кэшей при переключении. Страницы не копируются: один компонент + org-aware API-клиент.
API: вариант A - явная группа /api/admin/org/* с org-guard, контроллеры переиспользуют сервисы (fail-closed по построению, существующая матрица не трогается); вариант B - те же маршруты со scope-aware guard (один код, но нужно ослабить admin-guard'ы и каждая забытая проверка = утечка). Рекомендация: A для admin-порта + обязательный Scope в сервисах; для data-plane (native, /my/*, device API, web-client) - механика B. Ядро: Scope{Global, OrgId}, нулевое значение невалидно (OrgId=0 && !Global - ошибка, не match-all); scope из принципала из БД, не из JWT/body/query; глобальный админ выбирает org только через admin-only механизм с валидацией; direct object access - выборка по (id, scope); batch - все id в scope иначе отказ; чужой объект = ItemNotFound; org-роль не проходит глобальные guard'ы.

### A.2 Карта разделов админки
| Раздел | Класс | Обоснование |
|---|---|---|
| Dashboard/DashboardHome | org-scoped read + global-only | stats глобальны; org нужен OrgHome; health - серверная телеметрия |
| Metrics | global-only | runtime-снимок HBBS/HBBR |
| Devices/Peers | org-scoped | Peer.user_id владелец, group_id device group, presence по peer; org-админ видит только свою org; unowned peer (org 0) серверный; peer/simpleData org-ограничить |
| Device groups | org-scoped | справочник для назначения и CLI-поиска по имени |
| User groups | org-scoped | ACL внутри org; share/default группы свои в каждой org (DefaultGroupIdFor) |
| Tags | org-scoped via owner | Tag.user_id -> org |
| Address book admin | org-scoped via owner | AddressBook.user_id -> org |
| Collections | org-scoped via owner | AddressBookCollection.user_id |
| Collection rules | org-scoped | to_id в той же org |
| Share records | org-scoped read/revoke | ShareRecord.user_id -> org; токен - capability |
| Users/accounts | org-scoped | только члены своей org и не-глобальные аккаунты; глобальные admin/operator/auditor неприкосновенны |
| User tokens | org-scoped via owner | сессии пользователей org; UI можно отложить, отзыв обязателен |
| Device tokens | org-scoped credential | CLI сейчас назначает любое устройство; под org токен org-bound |
| Login logs | org-scoped read | LoginLog.user_id -> org; глобальное удаление - admin |
| Connection audit | org-scoped read | нет user_id, только peer_id/from_peer/registration_guid; org по GUID при записи |
| File audit | org-scoped read | то же |
| Server audit | org-scoped read | действия над объектами org; удаление - global admin |
| License | org-read-only проекция; мутации global-only | singleton установки; import/profile/revoke/reset-clock - только global |
| Settings/config | global-only | серверные/продуктовые настройки |
| OAuth providers | global-only | SSO установки; personal bind остаётся personal |
| Access control | global-only в v1 | singleton AccessPolicy; правила/гранты org-ограничены, org-интерфейс - поздний дизайн |
| RustDesk commands | global-only | командная плоскость сервера |
| Backup | global-only | архив всей установки |
| Custom builds/presets/GitHub | global-only | builder администратора установки; presets per-admin |
| File upload | global-only | public/upload builder'а |
| My/* | personal | owner-checked; share-picker не показывает чужие org |
| Native client | personal + org-bounded directory | директория по группе; share/admin не выходят за org |
| Web client | capability | share-токен = один peer и credentials; org у capability нет |
| Device management | org-bound credential | токен несёт org, проверяет peer/цель |
| Client reports | write-path без принципала | org из корреляции GUID при записи |
| Software updates | global-only | артефакты установки |

### A.3 Org-админка v1
Issue требует users + license. Рекомендуемый минимальный целостный v1: OrgHome (имя, пользователи, места, лицензия), OrgUsers CRUD (только не-глобальные), OrgLicense read-only, OrgAudit read-only (server audit своей org, login logs, conn/file audit устройств), OrgDevices read/assign/status, OrgDeviceGroups CRUD. Devices сверх issue - [Предложение], владелец решает v1 или v1.1.
Далее: v1.1 - address books/collections/rules/tags/shares, user groups, user tokens, device-token UI; v2 - org ACL-администрирование, org settings (MFA-политика), org_operator/org_auditor/billing viewer, org-bound device tokens, multi-org; hardening - MFA org_admin, org disable/delete UX, регистрационная политика, 10k.
Не входит: server/product settings, license mutations, OAuth providers, access control policy, backup, custom builds/presets/GitHub/upload, metrics/health, RustDesk commands, управление глобальными ролями/админами, создание/удаление org.

### A.4 Три вопроса пользователя
1) Почему только пользователи: v2 выводил состав из bullet'ов issue; это объяснение, не архитектурная необходимость. По коду user и device связаны (Peer.user_id/group_id, presence, AB, аудит по GUID). Users-only портал = только администрирование аккаунтов; модель v3 включает devices как org-ресурс, этапность - отдельно.
2) Если нужны устройства: та же модель - peers.organization_id (или вывод из verified owner/device group), device_groups.organization_id, org-bound device tokens, assignment с проверкой org. Новая схема org_devices не нужна. Поверхность - этап 5, изоляция - этап 4. Onboarding: deployment-токен org фиксирует identity; CLI может забрать unowned peer только при consumed deployment этой org.
3) Если без пользователей и устройств - только подключения: нельзя. Нужен минимум org_admin (войти в портал) и устройства, атрибутированные org. AuditConn/AuditFile не имеют user_id: peer_id/from_peer/registration_guid коррелируется с HBBS при записи; presence - свойство peer. Подключение принадлежит org только через устройство (GUID -> peer -> владелец/группа -> org). Org без пользователей/устройств имеет только строки org 0, видимые глобальным ролям. Честные сценарии: «только логи для комплаенса» = permission-подмножество (позднее org_auditor), а не другой продукт; «неуправляемые устройства» - сначала claim; «web-client share token» - capability без org, атрибуция через владельца peer. Поэтому v3 поддерживает «только подключения» как режим прав (audit-only org role) при минимальном org_admin и org-устройствах, но не как организацию без пользователей/устройств.

## B. Границы сущностей
Правило: scope-колонка нужна, если строка должна оставаться атрибутируемой после смены/удаления владельца или если она сама корень владения; иначе org выводится через владельца.
| Сущность | Org | Колонка | Почему |
|---|---|---|---|
| organizations | корень | - | новая таблица |
| users | членство (одна org в v1) | да + org_role | принципал, из него scope |
| peers | verified owner или device group | да (денормализовано) | переживает смену владельца; фильтр списков/presence; инвариант peer.org == owner.org == group.org |
| groups, device_groups | корень директории | да | ACL/device group не пересекают org; default/share группа на org |
| address_books, collections, rules, tags, share_records | user_id | нет (derive) | жизненный цикл у пользователя; v1 запрещает перенос user между org |
| login_logs | user на момент события | да | переживает удаление пользователя |
| audit_conns/audit_files | peer GUID на момент события | да | событие неизменяемо; перепривязка исказила бы аудит |
| server_audits | org контекста действия (объект), не актор | да | глобальный админ в org X -> запись X; operator_user_id остаётся снимком |
| device_api_tokens | org credential | да | authority |
| device_deployments | org identity | да | правило claim'а |
| user_tokens, user_thirds, mfa_challenges | user_id | нет | сессия/идентичность |
| user_group_rules, device_group_grants | группы на обоих концах | нет | cross-org отвергается при создании, evaluator fail-closed |
| License, settings, OAuth, access_policies, releases, builds, presets, GitHub, server commands, presence snapshot, version, data_migrations | глобально | нет | установка |

Детали: устройство -> org: verified owner -> его org; иначе device group -> org; иначе 0. Unverified owner не разрешение. Peer с владельцем org A и группой org B недопустим. Peer org 0 виден только глобальным; claim - глобальным admin/operator явно или org-токеном по consumed deployment. Address books: org через владельца; to_id в той же org; удаление пользователя каскадно удаляет AB (в org это данные org; в v1 предпочтительны disable + явный delete). Подключения: не отдельная сущность org, проекция устройств; org по GUID при записи; cross-org строку рекомендовано считать серверной (org 0) для глобального аудитора. Web-client share token: capability, org не имеет; владелец - org создателя ShareRecord; отзыв только своей org. Device tokens/deployments: org; CLI проверяет peer org == token org (или unowned + deployment org), target org == token org. Groups/DeviceGroups org-scoped, DefaultGroupIdFor(orgId).

## C. Роли и видимость
| Актор | Org-портал | Глобальная | Personal/native | Capability/device |
|---|---|---|---|---|
| org_admin | да, только своя | нет (403) | да | нет |
| org_member | нет (org-инфо в профиле) | нет | да | нет |
| global admin | да, выбранная org | да, всё | да | нет |
| global operator | нет | да, по guard'ам | да | нет |
| global auditor | нет | да, read-only | да | нет |
| anonymous/capability | нет | нет | нет | share token - один peer; device token - devices API |
Глобальные роли как сейчас; org-роль не проходит RequireRoles.
Видимость org_admin: users только своей org (глобальные admin/operator/auditor read-only с бейджем или скрыты - вопрос); devices только своей org; группы своей org; AB/tags/shares владельцев своей org; login logs пользователей org; conn/file audit устройств org; server audit своей org read-only; license-проекция без artifact/hash/scope/license_id; dashboard только счётчики org. route_names - только меню, каждый пункт - серверный scope.
Global admin switcher: селектор в UI, список admin-only; org_id принимается только от глобального админа, валидируется, никогда из body; «без фильтра» не существует: нет выбора - ошибка; org-админу org_id игнорируется; действия аудируются; переключение очищает Pinia-кэши.
Будущие org-роли: permission-имена org.users.read/create/update/delete/password_reset, org.devices.read/update/assign/delete, org.groups.manage, org.address_book.manage, org.audit.read, org.license.read, org.settings.manage; OrgPermissions(role) единственный источник; v1 org_admin -> все, org_member -> пусто; позже org_operator/org_auditor/billing; хранение v1 - users.org_role.
Инварианты: org-роль не даёт глобального; org-админ не управляет админами/глобальными ролями; не меняет свой org/organization_id/org_role; последний активный org_admin и глобальный admin сохраняются; чужой объект неотличим; межобъектные связи проверяются; organization_id=0 не грант; однотенантное поведение идентично.

## D. Примеры: что берём/отвергаем
Grafana: берём org switcher, org-scoped ресурсы при общей идентичности, org quotas; отвергаем дробление Enterprise-лицензии по org и глобальные basic-role правки. GitLab: берём два уровня, group audit, миграцию через Default Organization и поэтапную изоляцию; отвергаем Organization/Cell и per-group SAML/SCIM. Keycloak: org как мягкий контекст, org-группы; отвергаем org = realm. ZITADEL: IAM_*/ORG_* и «instance floor + org override»; полный policy-engine сейчас не берём (MFA - hardening). MinIO: если граница логическая, её прочность = policy engine; отвергаем tenant = deployment. Authentik: schema-per-tenant нежизнеспособна, brands - не тенанты; отвергаем отдельную схему/инстанс и отдельную лицензию на org. Tailscale: разделение ролей по функциям как направление, tailnet как граница, policy-тесты; полный RBAC не в v1. RustDesk Pro: admin role vs control role, таксономия group-scoped прав, аудит операций; отвергаем «group-scoped = org isolation». AWS: delegated admin != owner, guardrail не действует на самый привилегированный аккаунт, явный список действий; отвергаем отдельный AWS-аккаунт на org. Google Workspace: super vs delegated admin, delegated не управляет админами, OU = scope, privileges -> role; отвергаем OU-иерархию как тенантов.
Сводно: организации даём users (не-глобальные), devices, device groups, user groups, address books/collections/rules/tags/shares, login logs, conn/file audit read, org server audit read, dashboard-счётчики, license/seats read. Глобально: org CRUD, license mutations, server/product settings, OAuth providers, ACL policy, RustDesk commands, backup, custom builds/presets/GitHub/upload, metrics/health, глобальные роли и админы.

## E. Модель данных и миграция
E.1 Org-scoped/global/derived - таблица части B. Колонка только для стабильной атрибуции, иначе derive. peers.organization_id денормализуется ради частого фильтра списков/presence/аудита, цена - инвариант peer.org == owner.org == device_group.org в той же транзакции назначения + тест консистентности.
E.2 Колонки/индексы/уникальности/0: organizations(id, name varchar(128) NOT NULL DEFAULT '', status int NOT NULL DEFAULT 1, seat_limit int NOT NULL DEFAULT 0, created_at, updated_at) индекс (status), имя не уникально. users organization_id uint NOT NULL DEFAULT 0, org_role varchar(32) NOT NULL DEFAULT ''; индексы (org), (org, role), (org, status); username глобально уникален. peers organization_id; индексы (org), (org, user_id), (org, group_id), (org, last_online_time); guid глобально уникален. groups/device_groups organization_id + индекс; device groups рассмотреть unique (organization_id, name) для CLI - меняет текущее поведение, нужен preflight и решение владельца. login_logs organization_id + (org, created_at), (org, user_id, created_at). audit_conns/files organization_id + (org, created_at). server_audits organization_id + (org, created_at). device_api_tokens/deployments organization_id. Короткие имена (MySQL 64). 0 = не принадлежит организации/серверный уровень/unowned/вне org; никогда не матчится org-фильтром; OrgId=0 для org-принципала - ошибка; seat_limit 0 = лимит не задан; NULL для scope не использовать; существующие NULL-семантики не трогать.
E.3 Миграция (например 313): preflight (версия, backup, дубли, если добавляется уникальный индекс имён групп); DDL вне транзакции для MySQL; default org INSERT без явного id (LastInsertId); backfill в одной транзакции (groups/device groups -> users -> peers по owner/group -> user-owned -> login logs -> audit conn/file где GUID однозначно -> server_audits оставить 0; users.org_role admin -> org_admin, остальные org_member); маркер organization_backfill_v313 в data_migrations в той же транзакции; bootstrap свежей установки (org, группы с org, admin с org и org_role, DefaultGroupIdFor); проверка counts, отсутствие неожиданных 0, идемпотентность. Маркер - основной гейт; UPDATE WHERE organization_id = 0 только внутри маркер-гейта, иначе после отката/новых org-0 пользователей они были бы ошибочно привязаны к default org. 3 СУБД: SQLite (add column with default, сериализованные писатели), MySQL 8.4 (DDL отдельно), PostgreSQL 16 (sequence). Тесты по образцу apimain_role_migration_test.go с DESKFORGE_TEST_MYSQL_DSN/POSTGRES_DSN + sqlite. Backup/restore drill: 312 backup -> restore -> старт -> миграция -> проверки; 313 backup -> restore; BackupSchemaVersion - версия layout, не схемы. Откат: аддитивная миграция; старый бинарь игнорирует новые таблицы/колонки и не запускает миграцию; после отката старый бинарь создаёт строки org 0, повторный апгрейд по маркеру их не привяжет - останутся org 0 до явного назначения глобальным админом (безопаснее молчаливой привязки к org 1), документируется в runbook; иначе restore. Shadow-режим: после этапа 1 флаг OrganizationsEnabled=false, Scope вычисляется для каждого аутентифицированного запроса, логируются только счётчики (route class, scope kind, сколько строк отфильтровалось бы, сколько маршрутов без scope); на однотенантной установке неожиданных расхождений 0; затем enforcement (org-маршруты этап 2, data-plane этап 4). Без PII.
E.4 Новая org не получит данные старой: default org только существующим строкам в маркер-гейтованной миграции; все пути создания ставят org из принципала/цели, никогда default 1; DefaultGroupIdFor(org); Scope без дефолта; нет match-all; двухorg-фикстура на каждый список/объект/batch; username/guid глобальны как идентичность; переключение org очищает кэш; сервер не кэширует org-данные между запросами.

## F. План v3 (этапы 0-6)
Этап 0. Решения и baseline: v1-поверхность, org-per-account, org_admin = global self-service + org_admin, правило владения устройствами, seat-модель, политика регистрации/OAuth/LDAP, видимость cross-org подключений, может ли org_admin управлять org_admin'ами, поведение при истечении лицензии и удалении пользователя/org; route inventory как план теста. Приёмка: решения записаны в issue/ADR.
Этап 1. Схема и миграция в default org (поведение не меняется): Organization, org-колонки, индексы, backfill, маркер, bootstrap, DefaultGroupIdFor. Приёмка: fresh install и upgrade создают default org; строки атрибутированы; существующий suite зелёный; идемпотентно на 3 СУБД; backup drill. Тесты: миграция по образцу, bootstrap, DefaultGroupIdFor, повтор, сбой в середине откатывает данные и маркер, upgrade 312->313. Совместимость аддитивна. Файлы: api/model/organization.go, api/cmd/apimain.go, api/service/group.go, api/service/user.go, тесты в api/cmd/.
Этап 2. Ядро scope + org-контекст + глобальный CRUD организаций + read-only портал (за флагом): Scope, ScopeQuery/FirstInScope/AllInScope, org-принципал, OrganizationsEnabled=false, shadow-логи; /api/admin/organization/{list,create,detail,update,disable} только global admin; org-маршруты read-only: org/current, org/license, org/users (read), org/dashboard; route matrix test (public/personal/global-admin/org/device-token/capability, unclassified = fail). Приёмка: существующие маршруты не изменены; org-админ только org; global admin и org, и глобальные; shadow без неожиданных расхождений. Тесты: unit Scope, IDOR на org read, route matrix, org guard, injection header/query/body.
Этап 3. Управление пользователями org и места: create/update/status/delete/password reset; назначение только org_admin/org_member; запрет глобальных ролей; group_id только из групп org; last-admin/self-protection; отзыв всех user_tokens в той же транзакции; аудит. Seat enforcement: WithQuotaLock (process mutex) -> транзакция -> SELECT organization FOR UPDATE -> count(users in org) -> seat check -> глобальная квота -> INSERT + audit -> commit; порядок блокировок фиксирован (process mutex, затем строка org) против deadlock; глобальная квота - авторитетный потолок, seat_limit - делегированный per-org. Тесты: escalation (org_admin над глобальным admin/operator/auditor - отказ; смена своей org-роли - отказ), last-admin (в т.ч. параллельно), seat race (два create при limit-1 -> один), register/OAuth/LDAP bypass, group_id injection, IDOR/batch mixed org. Глобальные потоки не меняются.
Этап 4. Изоляция общих поверхностей - gate для второй org: native /api/users,/peers,/device-group/accessible,/ab/* (share-группа и admin-widening внутри org); peer/simpleData; share-picker (GroupUsersForShareChecked/GroupUsersChecked); device tokens/deployments/CLI (org-bound, проверка peer/target org, claim unowned только по consumed deployment); ACL cross-org отвергать при создании, evaluator fail-closed, UserMaxRule/collection to_id не пересекают org; DefaultGroupIdFor во всех путях (register, OAuth, LDAP - сейчас LDAP ставит GroupId=1); OAuth запрет молчаливой склейки по email в аккаунт другой org; политика регистрации в multi-org (org 0 или default - решение); login logs/audit scoping; web-client share semantics задокументированы. Приёмка: двухorg-фикстура; ни одна поверхность не отдаёт чужое; device token не назначает чужое. Тесты: cross-tenant matrix, device assignment via CLI/deploy, anonymous web-client (токен работает, чужих peer не перечисляет, expired/revoked нет, админский API недоступен), OAuth email, native directory, batch, ручная вставка ACL. Совместимость: формы native не меняются, только состав строк; однотенантное поведение идентично. Файлы: api/service/user.go, group.go, peer.go, device_cli.go, peer_assignment.go, access*.go, api/http/controller/api/group.go, webClient.go, api/http/router/*.
Этап 5. Devices/groups/address book/audit в org-портале: org device list/detail/status/assign/delete, device groups CRUD, AB/collections/rules/tags, share records read/revoke, login logs, conn/file audit read, server audit read, dashboard counts, полный license panel. Тесты: IDOR по каждому org-эндпоинту (user id, peer row/id, group id, device group id, collection/rule/tag/token/share/login/audit id), batch mixed org, dashboard counts, audit attribution, лицензионная проекция (show/hide на каждую фичу).
Этап 6. Hardening и раскатка: MFA для org_admin (второй этап), org_auditor/org_operator как расширение permission-мэппинга, org disable/delete UX + runbook, регистрационная политика, 10k benchmark, конкуренция админов, backup drill, документация, включение второй org в проде. Тесты: BenchmarkOrgUserList10k, параллельные admins, истечение лицензии, удаление/disable org, restore, MFA, полный набор этапов 1-5.

Матрица рискованных состояний: два org_admin понижают друг друга -> один успех, второй last-admin отказ, блокировки по id; два create при seat_limit-1 -> один успех (FOR UPDATE); org отключена -> следующий OrgContext 403; лицензия истекла между чтением и create -> атомарный отказ; удаление последнего org_admin -> отказ; удаление org с пользователями -> запрещено, только disable; restore старого backup -> миграция -> default org -> проверки; batch из двух org -> весь отвергнут; org-админ понижен во время сессии -> следующий запрос получает scope из БД.

## G. Риски и открытые вопросы (только продуктовые)
1. Seat-модель: seat_limit - жёсткий контрактный потолок или подсказка? Что видит org-админ при исчерпанной глобальной квоте другой org? (Технический дефолт: жёсткий, глобальная квота авторитетна, превышение - только повышением лимита global admin.)
2. Может ли org_admin управлять другими org_admin (создавать/понижать/удалять) или только org_member? Google запрещает delegated admin трогать админов; иначе нужен last-admin lock и вопрос континуитета при увольнении единственного org_admin.
3. Видимость глобальных аккаунтов внутри org: read-only с бейджем или скрывать?
4. Устройства в v1 или v1.1 (issue требует только users+license).
5. Удаление пользователя: каскадно удаляются AB, delete отклоняется при verified assignments; в org это удаление данных org: оставить, требовать reassignment или default disable?
6. Cross-org подключения: если концы разных org, кто видит строку? (Технический дефолт: серверная org 0 только глобальному аудитору, без утечки peer id второй org.)
7. Регистрация/OAuth/LDAP в multi-org: закрыть регистрацию, org 0 или default org? OAuth-склейка по email: глобальная идентичность или запрет привязки к чужой org? LDAP: сейчас GroupId = 1 - в какую org?
8. Сетевая изоляция между org: портал изолирует администрирование, но глобальная ACL может разрешать соединения между устройствами разных org (unassigned policy, switch). Ожидает ли владелец сетевой изоляции, а не только консольной?
9. Истечение лицензии: блокировать только создание пользователей/устройств или весь org-портал? Что с сессиями?
10. Удаление org: disable навсегда, удаление только пустой или каскад с runbook? Кто восстанавливает - backup?
11. Multi-org membership отложено; подтверждать ли задел сейчас (миграция users.organization_id -> membership-таблица позже)?
12. Billing/quota visibility: что org-админ видит о местах и квотах - только своё использование и лимит или глобальное использование?

Блокируют v1: 4 (объём devices), 7 (регистрация/OAuth/LDAP), 1 (seat), 5 (удаление пользователя), 2 (управление org_admin'ами).

## Откуда evidence
/tmp/opencode/admin-surface-inventory.md; /tmp/opencode/org-admin-examples.md; /tmp/opencode/issue-123-candidate-plan.md; issue #123; код (api/model/*, api/service/*, api/http/router/*, api/http/middleware/*, api/http/controller/*, api/cmd/apimain.go, admin-ui/src/router/index.ts, admin-ui/src/store/router.ts, rules/*.md, docs/ARCHITECTURE.md, api/README.md). Уточнения: LDAP ставит GroupId=1 (api/service/ldap.go:238); register/OAuth используют DefaultGroupId(); native-директория фильтруется по группе админа.
Рекомендуемая исполняющая роль: backend (Go API + миграции) для этапов 1-4, full-stack (Go + Vue) для этапа 5; независимый @tester обязателен на этапах 1, 4, 6.
