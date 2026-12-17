use async_trait::async_trait;
use hbb_common::{anyhow, log, ResultType};
use sqlx::{
    sqlite::SqliteConnectOptions, ConnectOptions, Connection, Error as SqlxError, SqliteConnection,
};
use std::{ops::DerefMut, str::FromStr};
//use sqlx::postgres::PgPoolOptions;
//use sqlx::mysql::MySqlPoolOptions;

type Pool = deadpool::managed::Pool<DbPool>;

pub struct DbPool {
    url: String,
}

#[async_trait]
impl deadpool::managed::Manager for DbPool {
    type Type = SqliteConnection;
    type Error = SqlxError;
    async fn create(&self) -> Result<SqliteConnection, SqlxError> {
        let mut opt = SqliteConnectOptions::from_str(&self.url).unwrap();
        opt.log_statements(log::LevelFilter::Debug);
        SqliteConnection::connect_with(&opt).await
    }
    async fn recycle(
        &self,
        obj: &mut SqliteConnection,
    ) -> deadpool::managed::RecycleResult<SqlxError> {
        Ok(obj.ping().await?)
    }
}

#[derive(Clone)]
pub struct Database {
    pool: Pool,
}

#[derive(Default)]
pub struct Peer {
    pub guid: Vec<u8>,
    pub id: String,
    pub uuid: Vec<u8>,
    pub pk: Vec<u8>,
    pub user: Option<Vec<u8>>,
    pub info: String,
    pub status: Option<i64>,
}

/// Registration projection read by the loopback `peer-get`/`peer-list`
/// commands. It deliberately excludes key material, user, note and info.
#[derive(Debug, Default, PartialEq)]
pub struct PeerRecord {
    pub guid: Vec<u8>,
    pub id: String,
    pub uuid: Vec<u8>,
    /// Raw `peer.status` marker; `None` when the column is NULL.
    pub status: Option<i64>,
    /// `created_at` as unix seconds, 0 when SQLite cannot interpret it.
    pub created_at: i64,
    /// Unix seconds of the last accepted registration, 0 when never seen.
    pub last_seen: i64,
}

/// `guid, id, uuid, status, created_at, last_seen` in that order.
type PeerRecordRow = (Vec<u8>, String, Vec<u8>, Option<i64>, i64, i64);

fn peer_record(row: PeerRecordRow) -> PeerRecord {
    PeerRecord {
        guid: row.0,
        id: row.1,
        uuid: row.2,
        status: row.3,
        created_at: row.4,
        last_seen: row.5,
    }
}

/// Minimum interval between two persisted `last_seen` writes for one device.
/// The conditional update enforces it in the database, so concurrent
/// registration paths cannot both write; the in-memory registration cache only
/// keeps the statement from running per packet.
pub const LAST_SEEN_WRITE_INTERVAL_SECONDS: i64 = 30;

/// Outcome of inserting one registration row.
pub enum InsertPeerOutcome {
    /// The row was inserted under this GUID.
    Inserted(Vec<u8>),
    /// The unique `peer.id` index already holds a registration for the id.
    IdExists,
    /// The registration cap refused a new id; nothing was written.
    Full,
}

/// Outcome of renaming one registration row.
pub enum RenamePeerOutcome {
    /// The GUID row now carries the new id.
    Renamed,
    /// No row matches the GUID and the id the caller believed current.
    NotFound,
    /// Another registration already owns the new id.
    IdExists,
}

/// Outcome of updating one registration's key material.
pub enum UpdatePkOutcome {
    /// The row matched `guid` + `id` and was updated; carries the persisted
    /// `status` marker read back from the same row.
    Updated(Option<i64>),
    /// No row matched the GUID and the id the caller believed current.
    NotFound,
}

/// Outcome of one registration lifecycle mutation addressed by GUID.
#[derive(Clone, Copy, Debug, Eq, PartialEq)]
pub enum PeerLifecycleOutcome {
    /// The statement changed the persisted row.
    Applied,
    /// No row carries the GUID.
    NotFound,
}

/// Whether `err` is a SQLite unique-constraint violation.
fn is_unique_violation(err: &SqlxError) -> bool {
    match err {
        SqlxError::Database(db) => matches!(
            db.code().as_deref(),
            // SQLITE_CONSTRAINT_PRIMARYKEY / SQLITE_CONSTRAINT_UNIQUE
            Some("1555") | Some("2067")
        ),
        _ => false,
    }
}

/// Whether a failed write hit the unique `peer.id` index (or another unique
/// constraint, which for this table means the same caller-visible outcome).
pub(crate) fn is_unique_violation_err(err: &anyhow::Error) -> bool {
    err.downcast_ref::<SqlxError>()
        .map(is_unique_violation)
        .unwrap_or(false)
}

impl Database {
    pub async fn new(url: &str) -> ResultType<Database> {
        if !std::path::Path::new(url).exists() {
            std::fs::File::create(url).ok();
        }
        let n: usize = std::env::var("MAX_DATABASE_CONNECTIONS")
            .unwrap_or_else(|_| "1".to_owned())
            .parse()
            .unwrap_or(1);
        log::debug!("MAX_DATABASE_CONNECTIONS={}", n);
        let pool = Pool::new(
            DbPool {
                url: url.to_owned(),
            },
            n,
        );
        let _ = pool.get().await?; // test
        let db = Database { pool };
        db.create_tables().await?;
        Ok(db)
    }

    async fn create_tables(&self) -> ResultType<()> {
        let mut conn = self.pool.get().await?;
        sqlx::query(include_str!("../schema.sql"))
            .execute(conn.deref_mut())
            .await?;
        // `create table if not exists` leaves an existing peer table as it
        // is, so a database created by an older build lacks columns added
        // since. Add them in place; the check keeps this idempotent and the
        // default keeps existing rows readable.
        let columns: Vec<String> = sqlx::query_scalar("select name from pragma_table_info('peer')")
            .fetch_all(conn.deref_mut())
            .await?;
        if !columns.iter().any(|column| column == "last_seen") {
            sqlx::query("alter table peer add column last_seen integer not null default 0")
                .execute(conn.deref_mut())
                .await?;
        }
        Ok(())
    }

    pub async fn count_peers(&self) -> ResultType<i64> {
        Ok(sqlx::query_scalar::<_, i64>("SELECT COUNT(*) FROM peer")
            .fetch_one(self.pool.get().await?.deref_mut())
            .await?)
    }

    pub async fn get_peer(&self, id: &str) -> ResultType<Option<Peer>> {
        Ok(sqlx::query_as!(
            Peer,
            "select guid, id, uuid, pk, user, status, info from peer where id = ?",
            id
        )
        .fetch_optional(self.pool.get().await?.deref_mut())
        .await?)
    }

    /// Read one registration projection by peer id.
    pub async fn get_peer_record(&self, id: &str) -> ResultType<Option<PeerRecord>> {
        let row = sqlx::query_as::<_, PeerRecordRow>(
            "select guid, id, uuid, status, \
             coalesce(cast(strftime('%s', created_at) as integer), 0), last_seen \
             from peer where id = ?",
        )
        .bind(id)
        .fetch_optional(self.pool.get().await?.deref_mut())
        .await?;
        Ok(row.map(peer_record))
    }

    /// Read one registration projection by its 16-byte GUID.
    pub async fn get_peer_record_by_guid(&self, guid: &[u8]) -> ResultType<Option<PeerRecord>> {
        let row = sqlx::query_as::<_, PeerRecordRow>(
            "select guid, id, uuid, status, \
             coalesce(cast(strftime('%s', created_at) as integer), 0), last_seen \
             from peer where guid = ?",
        )
        .bind(guid)
        .fetch_optional(self.pool.get().await?.deref_mut())
        .await?;
        Ok(row.map(peer_record))
    }

    /// Read one stable page of registration projections ordered by GUID.
    pub async fn list_peer_records(&self, offset: u32, limit: u32) -> ResultType<Vec<PeerRecord>> {
        let rows = sqlx::query_as::<_, PeerRecordRow>(
            "select guid, id, uuid, status, \
             coalesce(cast(strftime('%s', created_at) as integer), 0), last_seen \
             from peer order by guid limit ? offset ?",
        )
        .bind(limit as i64)
        .bind(offset as i64)
        .fetch_all(self.pool.get().await?.deref_mut())
        .await?;
        Ok(rows.into_iter().map(peer_record).collect())
    }

    /// Record that `id` was seen at `now` (unix seconds), at most once per
    /// [`LAST_SEEN_WRITE_INTERVAL_SECONDS`] per registration. The bound is a
    /// condition of the statement, so a restart or two concurrent registration
    /// paths cannot write more often. Returns whether the row was written.
    pub async fn touch_peer_last_seen(&self, id: &str, now: i64) -> ResultType<bool> {
        let done = sqlx::query("update peer set last_seen=? where id=? and last_seen < ?")
            .bind(now)
            .bind(id)
            .bind(now - LAST_SEEN_WRITE_INTERVAL_SECONDS)
            .execute(self.pool.get().await?.deref_mut())
            .await?;
        Ok(done.rows_affected() > 0)
    }

    pub async fn insert_peer(
        &self,
        id: &str,
        uuid: &[u8],
        pk: &[u8],
        info: &str,
    ) -> ResultType<InsertPeerOutcome> {
        let guid = uuid::Uuid::new_v4().as_bytes().to_vec();
        match sqlx::query!(
            "insert into peer(guid, id, uuid, pk, info) values(?, ?, ?, ?, ?)",
            guid,
            id,
            uuid,
            pk,
            info
        )
        .execute(self.pool.get().await?.deref_mut())
        .await
        {
            Ok(_) => Ok(InsertPeerOutcome::Inserted(guid)),
            Err(err) if is_unique_violation(&err) => Ok(InsertPeerOutcome::IdExists),
            Err(err) => Err(err.into()),
        }
    }

    /// Insert a registration like [`Database::insert_peer`], but refuse a new
    /// id once the table holds `cap` rows (`cap == 0` means unlimited). An id
    /// that already exists is still reported as [`InsertPeerOutcome::IdExists`]
    /// so the caller keeps its identity checks and adoption path; it does not
    /// increase the count. The cap check and the insert are one statement, so
    /// concurrent registrations cannot exceed the cap.
    pub async fn insert_peer_bounded(
        &self,
        id: &str,
        uuid: &[u8],
        pk: &[u8],
        info: &str,
        cap: usize,
    ) -> ResultType<InsertPeerOutcome> {
        let guid = uuid::Uuid::new_v4().as_bytes().to_vec();
        let done = sqlx::query(
            "insert into peer(guid, id, uuid, pk, info) \
             select ?, ?, ?, ?, ? \
             where ? = 0 or (select count(*) from peer) < ? \
                or exists(select 1 from peer where id = ?)",
        )
        .bind(&guid)
        .bind(id)
        .bind(uuid)
        .bind(pk)
        .bind(info)
        .bind(cap as i64)
        .bind(cap as i64)
        .bind(id)
        .execute(self.pool.get().await?.deref_mut())
        .await;
        match done {
            Ok(done) if done.rows_affected() == 0 => Ok(InsertPeerOutcome::Full),
            Ok(_) => Ok(InsertPeerOutcome::Inserted(guid)),
            Err(err) if is_unique_violation(&err) => Ok(InsertPeerOutcome::IdExists),
            Err(err) => Err(err.into()),
        }
    }

    pub async fn update_pk(
        &self,
        guid: &[u8],
        id: &str,
        pk: &[u8],
        info: &str,
    ) -> ResultType<UpdatePkOutcome> {
        let mut conn = self.pool.get().await?;
        let done = sqlx::query!(
            "update peer set pk=?, info=? where guid=? and id=?",
            pk,
            info,
            guid,
            id
        )
        .execute(conn.deref_mut())
        .await?;
        if done.rows_affected() == 0 {
            return Ok(UpdatePkOutcome::NotFound);
        }
        let status = sqlx::query_scalar::<_, Option<i64>>("select status from peer where guid=?")
            .bind(guid)
            .fetch_optional(conn.deref_mut())
            .await?
            .flatten();
        Ok(UpdatePkOutcome::Updated(status))
    }

    /// Rename one registration, keeping its GUID. `old_id` is the id the
    /// caller believes is current, so a stale request cannot rename a row
    /// that already moved. The unique `peer.id` index decides conflicts.
    pub async fn rename_peer(
        &self,
        guid: &[u8],
        old_id: &str,
        id: &str,
    ) -> ResultType<RenamePeerOutcome> {
        let result = sqlx::query("update peer set id=? where guid=? and id=?")
            .bind(id)
            .bind(guid)
            .bind(old_id)
            .execute(self.pool.get().await?.deref_mut())
            .await;
        match result {
            Ok(done) if done.rows_affected() > 0 => Ok(RenamePeerOutcome::Renamed),
            Ok(_) => Ok(RenamePeerOutcome::NotFound),
            Err(err) if is_unique_violation(&err) => Ok(RenamePeerOutcome::IdExists),
            Err(err) => Err(err.into()),
        }
    }

    /// Set one registration's `status` marker by GUID. `None` is the enabled
    /// default, `Some(0)` is also enabled and any other marker is disabled.
    /// The outcome is the statement's actual row count, so a caller never
    /// reports success for an unknown GUID.
    pub async fn set_peer_status_by_guid(
        &self,
        guid: &[u8],
        status: Option<i64>,
    ) -> ResultType<PeerLifecycleOutcome> {
        let done = sqlx::query("update peer set status=? where guid=?")
            .bind(status)
            .bind(guid)
            .execute(self.pool.get().await?.deref_mut())
            .await?;
        Ok(if done.rows_affected() > 0 {
            PeerLifecycleOutcome::Applied
        } else {
            PeerLifecycleOutcome::NotFound
        })
    }

    /// Delete one registration by GUID. A later registration for the same id
    /// inserts a fresh row with a new GUID and no inherited state.
    pub async fn delete_peer_by_guid(&self, guid: &[u8]) -> ResultType<PeerLifecycleOutcome> {
        let done = sqlx::query("delete from peer where guid=?")
            .bind(guid)
            .execute(self.pool.get().await?.deref_mut())
            .await?;
        Ok(if done.rows_affected() > 0 {
            PeerLifecycleOutcome::Applied
        } else {
            PeerLifecycleOutcome::NotFound
        })
    }

    /// Close the connection pool so later writes fail. Test-only.
    #[cfg(test)]
    pub(crate) fn close_for_test(&self) {
        self.pool.close();
    }

    /// Overwrite one registration's `status` marker. Test-only.
    #[cfg(test)]
    pub(crate) async fn set_peer_status_for_test(
        &self,
        id: &str,
        status: Option<i64>,
    ) -> ResultType<()> {
        sqlx::query("update peer set status=? where id=?")
            .bind(status)
            .bind(id)
            .execute(self.pool.get().await?.deref_mut())
            .await?;
        Ok(())
    }

    /// Overwrite one registration's `last_seen`. Test-only.
    #[cfg(test)]
    pub(crate) async fn set_peer_last_seen_for_test(
        &self,
        id: &str,
        last_seen: i64,
    ) -> ResultType<()> {
        sqlx::query("update peer set last_seen=? where id=?")
            .bind(last_seen)
            .bind(id)
            .execute(self.pool.get().await?.deref_mut())
            .await?;
        Ok(())
    }

    /// Delete one registration row. Test-only.
    #[cfg(test)]
    pub(crate) async fn delete_peer_for_test(&self, id: &str) -> ResultType<()> {
        sqlx::query("delete from peer where id=?")
            .bind(id)
            .execute(self.pool.get().await?.deref_mut())
            .await?;
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use hbb_common::tokio;
    use sqlx::{sqlite::SqliteConnectOptions, Connection, SqliteConnection};
    use std::str::FromStr;
    #[test]
    fn test_insert() {
        insert();
    }

    #[tokio::main(flavor = "multi_thread")]
    async fn insert() {
        let db = super::Database::new("test.sqlite3").await.unwrap();
        let mut jobs = vec![];
        for i in 0..10000 {
            let cloned = db.clone();
            let id = i.to_string();
            let a = tokio::spawn(async move {
                let empty_vec = Vec::new();
                cloned
                    .insert_peer(&id, &empty_vec, &empty_vec, "")
                    .await
                    .unwrap();
            });
            jobs.push(a);
        }
        for i in 0..10000 {
            let cloned = db.clone();
            let id = i.to_string();
            let a = tokio::spawn(async move {
                cloned.get_peer(&id).await.unwrap();
            });
            jobs.push(a);
        }
        hbb_common::futures::future::join_all(jobs).await;
    }

    #[tokio::test]
    async fn peer_records_are_read_by_id_guid_and_page() {
        let path = std::env::temp_dir().join(format!(
            "deskforge-peer-records-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        let db = super::Database::new(path.to_str().unwrap()).await.unwrap();
        let mut ids = Vec::new();
        for i in 0..5u8 {
            let id = format!("1234567{i}");
            db.insert_peer(&id, &[i; 4], b"pk", "{}").await.unwrap();
            ids.push(id);
        }

        let by_id = db.get_peer_record(&ids[2]).await.unwrap().unwrap();
        assert_eq!(by_id.id, ids[2]);
        assert_eq!(by_id.uuid, vec![2, 2, 2, 2]);
        assert_eq!(by_id.status, None);
        assert_eq!(by_id.guid.len(), 16);
        assert!(by_id.created_at > 0);
        assert_eq!(by_id.last_seen, 0);
        assert_eq!(
            db.get_peer_record_by_guid(&by_id.guid).await.unwrap(),
            Some(by_id)
        );
        assert!(db.get_peer_record("missing").await.unwrap().is_none());
        assert!(db
            .get_peer_record_by_guid(&[0u8; 16])
            .await
            .unwrap()
            .is_none());

        let all = db.list_peer_records(0, 100).await.unwrap();
        assert_eq!(all.len(), 5);
        let mut sorted: Vec<_> = all.iter().map(|r| r.guid.clone()).collect();
        sorted.sort();
        assert_eq!(
            all.iter().map(|r| r.guid.clone()).collect::<Vec<_>>(),
            sorted
        );
        let page = db.list_peer_records(1, 2).await.unwrap();
        assert_eq!(page.len(), 2);
        assert_eq!(page[0].guid, all[1].guid);
        assert_eq!(page[1].guid, all[2].guid);
        assert!(db.list_peer_records(10, 100).await.unwrap().is_empty());

        drop(db);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn last_seen_writes_are_bounded_by_the_statement() {
        let path = std::env::temp_dir().join(format!(
            "deskforge-peer-last-seen-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        let db = super::Database::new(path.to_str().unwrap()).await.unwrap();
        db.insert_peer("123456789", b"uuid", b"pk", "{}")
            .await
            .unwrap();
        let last_seen = |db: &super::Database| {
            let db = db.clone();
            async move {
                db.get_peer_record("123456789")
                    .await
                    .unwrap()
                    .unwrap()
                    .last_seen
            }
        };
        assert_eq!(last_seen(&db).await, 0);
        assert!(db.touch_peer_last_seen("123456789", 1000).await.unwrap());
        assert_eq!(last_seen(&db).await, 1000);
        // Inside the interval the stored value is not older than the
        // threshold, so the conditional update matches nothing.
        assert!(!db.touch_peer_last_seen("123456789", 1029).await.unwrap());
        assert_eq!(last_seen(&db).await, 1000);
        // Exactly one interval later is still the boundary, not past it.
        assert!(!db.touch_peer_last_seen("123456789", 1030).await.unwrap());
        assert_eq!(last_seen(&db).await, 1000);
        assert!(db.touch_peer_last_seen("123456789", 1031).await.unwrap());
        assert_eq!(last_seen(&db).await, 1031);
        // An unknown registration is a no-op, not an error.
        assert!(!db.touch_peer_last_seen("missing", 2000).await.unwrap());

        drop(db);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn registration_lifecycle_mutations_are_typed() {
        let path = std::env::temp_dir().join(format!(
            "deskforge-peer-lifecycle-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        let db = super::Database::new(path.to_str().unwrap()).await.unwrap();
        let super::InsertPeerOutcome::Inserted(guid) = db
            .insert_peer("123456789", b"uuid", b"pk", "{}")
            .await
            .unwrap()
        else {
            panic!("unexpected insert outcome");
        };
        assert_eq!(
            db.set_peer_status_by_guid(&guid, Some(1)).await.unwrap(),
            super::PeerLifecycleOutcome::Applied
        );
        assert_eq!(
            db.get_peer("123456789").await.unwrap().unwrap().status,
            Some(1)
        );
        // Re-applying the same marker still matches the row: idempotent.
        assert_eq!(
            db.set_peer_status_by_guid(&guid, Some(1)).await.unwrap(),
            super::PeerLifecycleOutcome::Applied
        );
        assert_eq!(
            db.set_peer_status_by_guid(&[0u8; 16], Some(1))
                .await
                .unwrap(),
            super::PeerLifecycleOutcome::NotFound
        );
        assert_eq!(
            db.delete_peer_by_guid(&guid).await.unwrap(),
            super::PeerLifecycleOutcome::Applied
        );
        assert!(db.get_peer("123456789").await.unwrap().is_none());
        assert_eq!(
            db.delete_peer_by_guid(&guid).await.unwrap(),
            super::PeerLifecycleOutcome::NotFound
        );
        drop(db);
        let _ = std::fs::remove_file(path);
    }

    #[tokio::test]
    async fn existing_peer_table_gains_last_seen() {
        let path = std::env::temp_dir().join(format!(
            "deskforge-peer-upgrade-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        // A peer table from before last_seen existed, with one registration.
        {
            let options = SqliteConnectOptions::from_str(path.to_str().unwrap())
                .unwrap()
                .create_if_missing(true);
            let mut conn = SqliteConnection::connect_with(&options).await.unwrap();
            sqlx::query(
                "create table peer (\
                 guid blob primary key not null, id varchar(100) not null, \
                 uuid blob not null, pk blob not null, \
                 created_at datetime not null default(current_timestamp), \
                 user blob, status tinyint, note varchar(300), info text not null\
                 ) without rowid",
            )
            .execute(&mut conn)
            .await
            .unwrap();
            sqlx::query("insert into peer(guid, id, uuid, pk, info) values(x'00', '123456789', x'01', x'02', '{}')")
                .execute(&mut conn)
                .await
                .unwrap();
            conn.close().await.unwrap();
        }

        let db = super::Database::new(path.to_str().unwrap()).await.unwrap();
        let record = db.get_peer_record("123456789").await.unwrap().unwrap();
        assert_eq!(record.last_seen, 0);
        assert!(db.touch_peer_last_seen("123456789", 500).await.unwrap());
        assert_eq!(
            db.get_peer_record("123456789")
                .await
                .unwrap()
                .unwrap()
                .last_seen,
            500
        );

        drop(db);
        let _ = std::fs::remove_file(path);
    }
}
