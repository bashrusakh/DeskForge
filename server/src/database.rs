use hbb_common::{anyhow, bail, log, ResultType};
use sqlx::{
    sqlite::{SqliteConnectOptions, SqliteJournalMode, SqlitePoolOptions},
    ConnectOptions, Error as SqlxError, Row, SqlitePool,
};
use std::str::FromStr;

#[derive(Clone)]
pub struct Database {
    pub(crate) pool: SqlitePool,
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

/// Most `last_seen` rows one flush transaction writes. A flush normally holds
/// a second of marks; the chunk keeps a burst from holding one write
/// transaction (and its connection) for an unbounded time.
pub const LAST_SEEN_FLUSH_CHUNK: usize = 1024;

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

/// Record that `id` was seen at `now`: one conditional statement shared by the
/// single and batched writes. The condition is the per-device write bound, so
/// no caller can write more often than [`LAST_SEEN_WRITE_INTERVAL_SECONDS`].
async fn touch_last_seen_on<'e, E>(executor: E, id: &str, now: i64) -> ResultType<bool>
where
    E: sqlx::Executor<'e, Database = sqlx::Sqlite>,
{
    let done = sqlx::query("update peer set last_seen=? where id=? and last_seen < ?")
        .bind(now)
        .bind(id)
        .bind(now - LAST_SEEN_WRITE_INTERVAL_SECONDS)
        .execute(executor)
        .await?;
    Ok(done.rows_affected() > 0)
}

impl Database {
    pub async fn new(url: &str) -> ResultType<Database> {
        if url.trim().is_empty() {
            bail!("DB_URL must not be empty");
        }
        let opt = SqliteConnectOptions::from_str(url)?
            .create_if_missing(true)
            // WAL lets readers proceed while one writer commits; the default
            // rollback journal blocks them. `synchronous` is deliberately left
            // at SQLite's FULL default: WAL must not weaken durability.
            .journal_mode(SqliteJournalMode::Wal)
            .log_statements(log::LevelFilter::Debug);
        let n: usize = std::env::var("MAX_DATABASE_CONNECTIONS")
            .unwrap_or_else(|_| "1".to_owned())
            .parse()
            .unwrap_or(1);
        let n = u32::try_from(n).unwrap_or(u32::MAX).max(1);
        log::debug!("MAX_DATABASE_CONNECTIONS={}", n);
        let pool = SqlitePoolOptions::new()
            .max_connections(n)
            .connect_with(opt)
            .await?;
        // An in-memory SQLite database lives only as long as its connections;
        // the pool's idle timeout could close it and destroy the schema, so
        // require a file-backed database. Ask SQLite itself which file backs
        // `main` instead of re-parsing the connection URL: this covers
        // `:memory:`, `file::memory:`, `mode=memory` and every encoded variant
        // with SQLite's own semantics.
        let mut conn = pool.acquire().await?;
        let main_file: Option<String> =
            sqlx::query_scalar("select file from pragma_database_list where name = 'main'")
                .fetch_one(&mut *conn)
                .await?;
        drop(conn);
        if main_file.as_deref().unwrap_or_default().is_empty() {
            pool.close().await;
            bail!("DB_URL must be a file-backed SQLite path");
        }
        let db = Database { pool };
        db.create_tables().await?;
        Ok(db)
    }

    async fn create_tables(&self) -> ResultType<()> {
        let mut conn = self.pool.acquire().await?;
        sqlx::query(include_str!("../schema.sql"))
            .execute(&mut *conn)
            .await?;
        // `create table if not exists` leaves an existing peer table as it
        // is, so a database created by an older build lacks columns added
        // since. Add them in place; the check keeps this idempotent and the
        // default keeps existing rows readable.
        let columns: Vec<String> = sqlx::query_scalar("select name from pragma_table_info('peer')")
            .fetch_all(&mut *conn)
            .await?;
        if !columns.iter().any(|column| column == "last_seen") {
            sqlx::query("alter table peer add column last_seen integer not null default 0")
                .execute(&mut *conn)
                .await?;
        }
        Ok(())
    }

    pub async fn count_peers(&self) -> ResultType<i64> {
        let mut conn = self.pool.acquire().await?;
        Ok(sqlx::query_scalar::<_, i64>("SELECT COUNT(*) FROM peer")
            .fetch_one(&mut *conn)
            .await?)
    }

    pub async fn get_peer(&self, id: &str) -> ResultType<Option<Peer>> {
        let mut conn = self.pool.acquire().await?;
        let row =
            sqlx::query("select guid, id, uuid, pk, user, status, info from peer where id = ?")
                .bind(id)
                .fetch_optional(&mut *conn)
                .await?;
        Ok(match row {
            Some(row) => Some(Peer {
                guid: row.try_get("guid")?,
                id: row.try_get("id")?,
                uuid: row.try_get("uuid")?,
                pk: row.try_get("pk")?,
                user: row.try_get("user")?,
                info: row.try_get("info")?,
                status: row.try_get("status")?,
            }),
            None => None,
        })
    }

    /// Read one registration projection by peer id.
    pub async fn get_peer_record(&self, id: &str) -> ResultType<Option<PeerRecord>> {
        let mut conn = self.pool.acquire().await?;
        let row = sqlx::query_as::<_, PeerRecordRow>(
            "select guid, id, uuid, status, \
             coalesce(cast(strftime('%s', created_at) as integer), 0), last_seen \
             from peer where id = ?",
        )
        .bind(id)
        .fetch_optional(&mut *conn)
        .await?;
        Ok(row.map(peer_record))
    }

    /// Read one registration projection by its 16-byte GUID.
    pub async fn get_peer_record_by_guid(&self, guid: &[u8]) -> ResultType<Option<PeerRecord>> {
        let mut conn = self.pool.acquire().await?;
        let row = sqlx::query_as::<_, PeerRecordRow>(
            "select guid, id, uuid, status, \
             coalesce(cast(strftime('%s', created_at) as integer), 0), last_seen \
             from peer where guid = ?",
        )
        .bind(guid)
        .fetch_optional(&mut *conn)
        .await?;
        Ok(row.map(peer_record))
    }

    /// Read one stable page of registration projections ordered by GUID.
    pub async fn list_peer_records(&self, offset: u32, limit: u32) -> ResultType<Vec<PeerRecord>> {
        let mut conn = self.pool.acquire().await?;
        let rows = sqlx::query_as::<_, PeerRecordRow>(
            "select guid, id, uuid, status, \
             coalesce(cast(strftime('%s', created_at) as integer), 0), last_seen \
             from peer order by guid limit ? offset ?",
        )
        .bind(limit as i64)
        .bind(offset as i64)
        .fetch_all(&mut *conn)
        .await?;
        Ok(rows.into_iter().map(peer_record).collect())
    }

    /// Record that `id` was seen at `now` (unix seconds), at most once per
    /// [`LAST_SEEN_WRITE_INTERVAL_SECONDS`] per registration. The bound is a
    /// condition of the statement, so a restart or two concurrent registration
    /// paths cannot write more often. Returns whether the row was written.
    /// Test-only: production writes go through [`Database::touch_peers_last_seen`].
    #[cfg(test)]
    pub async fn touch_peer_last_seen(&self, id: &str, now: i64) -> ResultType<bool> {
        let mut conn = self.pool.acquire().await?;
        touch_last_seen_on(&mut *conn, id, now).await
    }

    /// The batched form of the conditional last-seen touch: many registrations
    /// in one transaction per [`LAST_SEEN_FLUSH_CHUNK`] entries, with the same
    /// conditional statements and the same per-device bound, but one commit
    /// (one fsync) per chunk instead of one per device. Returns the number of
    /// rows written.
    pub async fn touch_peers_last_seen(&self, entries: &[(String, i64)]) -> ResultType<usize> {
        let mut written = 0usize;
        for chunk in entries.chunks(LAST_SEEN_FLUSH_CHUNK) {
            let mut tx = self.pool.begin().await?;
            for (id, now) in chunk {
                if touch_last_seen_on(&mut *tx, id, *now).await? {
                    written += 1;
                }
            }
            tx.commit().await?;
        }
        Ok(written)
    }

    pub async fn insert_peer(
        &self,
        id: &str,
        uuid: &[u8],
        pk: &[u8],
        info: &str,
    ) -> ResultType<InsertPeerOutcome> {
        let guid = uuid::Uuid::new_v4().as_bytes().to_vec();
        let mut conn = self.pool.acquire().await?;
        match sqlx::query("insert into peer(guid, id, uuid, pk, info) values(?, ?, ?, ?, ?)")
            .bind(&guid)
            .bind(id)
            .bind(uuid)
            .bind(pk)
            .bind(info)
            .execute(&mut *conn)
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
        // The cap is a usize operator policy; the SQL comparison is signed.
        // Saturate instead of wrapping a very large cap into a negative bound.
        let cap = i64::try_from(cap).unwrap_or(i64::MAX);
        let mut conn = self.pool.acquire().await?;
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
        .bind(cap)
        .bind(cap)
        .bind(id)
        .execute(&mut *conn)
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
        let mut conn = self.pool.acquire().await?;
        let done = sqlx::query("update peer set pk=?, info=? where guid=? and id=?")
            .bind(pk)
            .bind(info)
            .bind(guid)
            .bind(id)
            .execute(&mut *conn)
            .await?;
        if done.rows_affected() == 0 {
            return Ok(UpdatePkOutcome::NotFound);
        }
        let status = sqlx::query_scalar::<_, Option<i64>>("select status from peer where guid=?")
            .bind(guid)
            .fetch_optional(&mut *conn)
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
        let mut conn = self.pool.acquire().await?;
        let result = sqlx::query("update peer set id=? where guid=? and id=?")
            .bind(id)
            .bind(guid)
            .bind(old_id)
            .execute(&mut *conn)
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
        let mut conn = self.pool.acquire().await?;
        let done = sqlx::query("update peer set status=? where guid=?")
            .bind(status)
            .bind(guid)
            .execute(&mut *conn)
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
        let mut conn = self.pool.acquire().await?;
        let done = sqlx::query("delete from peer where guid=?")
            .bind(guid)
            .execute(&mut *conn)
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
        use hbb_common::futures::FutureExt;
        // A dropped future does nothing, so poll once: that marks the pool
        // closed and later writes fail.
        let _ = self.pool.close().now_or_never();
    }

    /// Overwrite one registration's `status` marker. Test-only.
    #[cfg(test)]
    pub(crate) async fn set_peer_status_for_test(
        &self,
        id: &str,
        status: Option<i64>,
    ) -> ResultType<()> {
        let mut conn = self.pool.acquire().await?;
        sqlx::query("update peer set status=? where id=?")
            .bind(status)
            .bind(id)
            .execute(&mut *conn)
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
        let mut conn = self.pool.acquire().await?;
        sqlx::query("update peer set last_seen=? where id=?")
            .bind(last_seen)
            .bind(id)
            .execute(&mut *conn)
            .await?;
        Ok(())
    }

    /// Delete one registration row. Test-only.
    #[cfg(test)]
    pub(crate) async fn delete_peer_for_test(&self, id: &str) -> ResultType<()> {
        let mut conn = self.pool.acquire().await?;
        sqlx::query("delete from peer where id=?")
            .bind(id)
            .execute(&mut *conn)
            .await?;
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use hbb_common::tokio;
    use sqlx::{sqlite::SqliteConnectOptions, Connection, SqliteConnection};
    use std::str::FromStr;

    #[tokio::test]
    async fn wal_journal_mode_keeps_full_synchronous() {
        let path =
            std::env::temp_dir().join(format!("deskforge-db-wal-{}.sqlite3", uuid::Uuid::new_v4()));
        let db = super::Database::new(path.to_str().unwrap()).await.unwrap();
        let mut conn = db.pool.acquire().await.unwrap();
        let journal: String = sqlx::query_scalar("pragma journal_mode")
            .fetch_one(&mut *conn)
            .await
            .unwrap();
        assert_eq!(journal.to_ascii_lowercase(), "wal");
        let synchronous: i64 = sqlx::query_scalar("pragma synchronous")
            .fetch_one(&mut *conn)
            .await
            .unwrap();
        // SQLite's FULL default: WAL must not weaken durability silently.
        assert_eq!(synchronous, 2);
        drop(conn);
        db.pool.close().await;
        for suffix in ["", "-wal", "-shm"] {
            let _ = std::fs::remove_file(format!("{}{suffix}", path.display()));
        }
    }

    #[tokio::test]
    async fn batched_last_seen_writes_keep_the_per_device_condition() {
        let path = std::env::temp_dir().join(format!(
            "deskforge-db-last-seen-batch-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        let db = super::Database::new(path.to_str().unwrap()).await.unwrap();
        db.insert_peer("111111111", b"uuid-a", b"pk", "{}")
            .await
            .unwrap();
        db.insert_peer("222222222", b"uuid-b", b"pk", "{}")
            .await
            .unwrap();
        let batch = vec![
            ("111111111".to_owned(), 1000),
            ("222222222".to_owned(), 1000),
        ];
        assert_eq!(db.touch_peers_last_seen(&batch).await.unwrap(), 2);
        // Inside the interval only the device past its own bound is written.
        let batch = vec![
            ("111111111".to_owned(), 1010),
            ("222222222".to_owned(), 1031),
        ];
        assert_eq!(db.touch_peers_last_seen(&batch).await.unwrap(), 1);
        assert_eq!(
            db.get_peer_record("111111111")
                .await
                .unwrap()
                .unwrap()
                .last_seen,
            1000
        );
        assert_eq!(
            db.get_peer_record("222222222")
                .await
                .unwrap()
                .unwrap()
                .last_seen,
            1031
        );
        assert_eq!(db.touch_peers_last_seen(&[]).await.unwrap(), 0);
        db.pool.close().await;
        for suffix in ["", "-wal", "-shm"] {
            let _ = std::fs::remove_file(format!("{}{suffix}", path.display()));
        }
    }

    #[test]
    fn test_insert() {
        insert();
    }

    #[test]
    fn test_peer_roundtrip() {
        roundtrip();
    }

    #[tokio::test]
    async fn a_cap_beyond_i64_does_not_wrap() {
        let path = std::env::temp_dir().join(format!(
            "deskforge-peer-cap-{}.sqlite3",
            uuid::Uuid::new_v4()
        ));
        let db = super::Database::new(path.to_str().unwrap()).await.unwrap();
        // usize::MAX exceeds i64::MAX on 64-bit: the cap must saturate, not
        // become a negative SQL bound that rejects every insert.
        assert!(matches!(
            db.insert_peer_bounded("peer-1", &[1], &[2], "{}", usize::MAX)
                .await
                .unwrap(),
            super::InsertPeerOutcome::Inserted(_)
        ));
        db.pool.close().await;
        let _ = std::fs::remove_file(path);
    }

    #[tokio::main(flavor = "multi_thread")]
    async fn roundtrip() {
        let path = "test_peer_roundtrip.sqlite3";
        let _ = std::fs::remove_file(path);
        let db = super::Database::new(path).await.unwrap();
        assert_eq!(db.count_peers().await.unwrap(), 0);
        let super::InsertPeerOutcome::Inserted(guid) = db
            .insert_peer("peer-1", &[1, 2, 3], &[4, 5], "info-1")
            .await
            .unwrap()
        else {
            panic!("unexpected insert outcome");
        };
        assert_eq!(guid.len(), 16);
        let peer = db.get_peer("peer-1").await.unwrap().unwrap();
        assert_eq!(peer.guid, guid);
        assert_eq!(peer.id, "peer-1");
        assert_eq!(peer.uuid, vec![1, 2, 3]);
        assert_eq!(peer.pk, vec![4, 5]);
        assert_eq!(peer.user, None);
        assert_eq!(peer.info, "info-1");
        assert_eq!(peer.status, None);
        {
            let mut conn = db.pool.acquire().await.unwrap();
            sqlx::query("update peer set user = ?, status = ? where id = ?")
                .bind(b"user-1".as_slice())
                .bind(7i64)
                .bind("peer-1")
                .execute(&mut *conn)
                .await
                .unwrap();
        }
        let peer = db.get_peer("peer-1").await.unwrap().unwrap();
        assert_eq!(peer.user, Some(b"user-1".to_vec()));
        assert_eq!(peer.status, Some(7));
        assert!(db.get_peer("missing").await.unwrap().is_none());
        let super::UpdatePkOutcome::Updated(status) = db
            .update_pk(&guid, "peer-1", &[9, 9], "info-2")
            .await
            .unwrap()
        else {
            panic!("unexpected update outcome");
        };
        assert_eq!(status, Some(7));
        assert!(matches!(
            db.rename_peer(&guid, "peer-1", "peer-2").await.unwrap(),
            super::RenamePeerOutcome::Renamed
        ));
        assert!(db.get_peer("peer-1").await.unwrap().is_none());
        let peer = db.get_peer("peer-2").await.unwrap().unwrap();
        assert_eq!(peer.guid, guid);
        assert_eq!(peer.id, "peer-2");
        assert_eq!(peer.uuid, vec![1, 2, 3]);
        assert_eq!(peer.pk, vec![9, 9]);
        assert_eq!(peer.info, "info-2");
        assert_eq!(db.count_peers().await.unwrap(), 1);
        db.pool.close().await;
        let _ = std::fs::remove_file(path);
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

    #[test]
    fn test_reject_in_memory_database_urls() {
        reject_in_memory();
    }

    #[tokio::main(flavor = "current_thread")]
    async fn reject_in_memory() {
        // Exact :memory:, a mode=memory URI, the file: URI spelling and encoded
        // variants (including an encoded `?mode=memory` inside the filename,
        // which SQLite decodes as a URI) must all be rejected based on what
        // SQLite reports for the main database.
        for url in [
            ":memory:",
            "file:foo?mode=memory",
            "file::memory:?cache=shared",
            "file:foo?%6dode=%6demory",
            "file:foo?mode=%6demory",
            "file:foo%3Fmode%3Dmemory",
        ] {
            match super::Database::new(url).await {
                Ok(_) => panic!("accepted in-memory database URL {url}"),
                Err(err) => {
                    assert!(err.to_string().contains("file-backed"), "{url}: {err}")
                }
            }
        }
    }

    #[test]
    fn test_reject_empty_database_url() {
        reject_empty();
    }

    #[tokio::main(flavor = "current_thread")]
    async fn reject_empty() {
        for url in ["", "   "] {
            match super::Database::new(url).await {
                Ok(_) => panic!("accepted empty database URL {url:?}"),
                Err(err) => assert!(err.to_string().contains("must not be empty"), "{err}"),
            }
        }
    }

    #[test]
    fn test_accept_file_path_with_memory_substrings() {
        accept_memory_substring_path();
    }

    #[tokio::main(flavor = "current_thread")]
    async fn accept_memory_substring_path() {
        // ":memory:" and "mode=memory" are only special as exact filenames or
        // query parameters, so ordinary paths containing them must work.
        let mut names = vec!["mode=memory.db"];
        // ':' is not a valid character in Windows file names.
        #[cfg(unix)]
        names.push(":memory:.db");
        for name in names {
            let dir =
                std::env::temp_dir().join(format!("deskforge-db-url-{}", uuid::Uuid::new_v4()));
            let path = dir.join("data").join(name);
            std::fs::create_dir_all(path.parent().unwrap()).unwrap();
            let db = super::Database::new(path.to_str().unwrap()).await.unwrap();
            db.pool.close().await;
            assert!(path.exists());
            let _ = std::fs::remove_dir_all(&dir);
        }
    }
}
