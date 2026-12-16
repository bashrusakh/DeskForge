use hbb_common::{anyhow, bail, log, ResultType};
use sqlx::{
    sqlite::{SqliteConnectOptions, SqlitePoolOptions},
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
}

/// `guid, id, uuid, status, created_at` in that order.
type PeerRecordRow = (Vec<u8>, String, Vec<u8>, Option<i64>, i64);

fn peer_record(row: PeerRecordRow) -> PeerRecord {
    PeerRecord {
        guid: row.0,
        id: row.1,
        uuid: row.2,
        status: row.3,
        created_at: row.4,
    }
}

/// Outcome of inserting one registration row.
pub enum InsertPeerOutcome {
    /// The row was inserted under this GUID.
    Inserted(Vec<u8>),
    /// The unique `peer.id` index already holds a registration for the id.
    IdExists,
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
        if url.trim().is_empty() {
            bail!("DB_URL must not be empty");
        }
        let opt = SqliteConnectOptions::from_str(url)?
            .create_if_missing(true)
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
        let row = sqlx::query_as::<_, PeerRecordRow>(
            "select guid, id, uuid, status, \
             coalesce(cast(strftime('%s', created_at) as integer), 0) \
             from peer where id = ?",
        )
        .bind(id)
        .fetch_optional(&mut *self.pool.acquire().await?)
        .await?;
        Ok(row.map(peer_record))
    }

    /// Read one registration projection by its 16-byte GUID.
    pub async fn get_peer_record_by_guid(&self, guid: &[u8]) -> ResultType<Option<PeerRecord>> {
        let row = sqlx::query_as::<_, PeerRecordRow>(
            "select guid, id, uuid, status, \
             coalesce(cast(strftime('%s', created_at) as integer), 0) \
             from peer where guid = ?",
        )
        .bind(guid)
        .fetch_optional(&mut *self.pool.acquire().await?)
        .await?;
        Ok(row.map(peer_record))
    }

    /// Read one stable page of registration projections ordered by GUID.
    pub async fn list_peer_records(&self, offset: u32, limit: u32) -> ResultType<Vec<PeerRecord>> {
        let rows = sqlx::query_as::<_, PeerRecordRow>(
            "select guid, id, uuid, status, \
             coalesce(cast(strftime('%s', created_at) as integer), 0) \
             from peer order by guid limit ? offset ?",
        )
        .bind(limit as i64)
        .bind(offset as i64)
        .fetch_all(&mut *self.pool.acquire().await?)
        .await?;
        Ok(rows.into_iter().map(peer_record).collect())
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

    pub async fn update_pk(
        &self,
        guid: &[u8],
        id: &str,
        pk: &[u8],
        info: &str,
    ) -> ResultType<UpdatePkOutcome> {
        let mut conn = self.pool.acquire().await?;
        let done = sqlx::query("update peer set id=?, pk=?, info=? where guid=? and id=?")
            .bind(id)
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
        let result = sqlx::query("update peer set id=? where guid=? and id=?")
            .bind(id)
            .bind(guid)
            .bind(old_id)
            .execute(&mut *self.pool.acquire().await?)
            .await;
        match result {
            Ok(done) if done.rows_affected() > 0 => Ok(RenamePeerOutcome::Renamed),
            Ok(_) => Ok(RenamePeerOutcome::NotFound),
            Err(err) if is_unique_violation(&err) => Ok(RenamePeerOutcome::IdExists),
            Err(err) => Err(err.into()),
        }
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
            .execute(&mut *self.pool.acquire().await?)
            .await?;
        Ok(())
    }

    /// Delete one registration row. Test-only.
    #[cfg(test)]
    pub(crate) async fn delete_peer_for_test(&self, id: &str) -> ResultType<()> {
        sqlx::query("delete from peer where id=?")
            .bind(id)
            .execute(&mut *self.pool.acquire().await?)
            .await?;
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use hbb_common::tokio;
    #[test]
    fn test_insert() {
        insert();
    }

    #[test]
    fn test_peer_roundtrip() {
        roundtrip();
    }

    #[tokio::main(flavor = "multi_thread")]
    async fn roundtrip() {
        let path = "test_peer_roundtrip.sqlite3";
        let _ = std::fs::remove_file(path);
        let db = super::Database::new(path).await.unwrap();
        assert_eq!(db.count_peers().await.unwrap(), 0);
        let guid = match db
            .insert_peer("peer-1", &[1, 2, 3], &[4, 5], "info-1")
            .await
            .unwrap()
        {
            super::InsertPeerOutcome::Inserted(guid) => guid,
            _ => panic!("expected a fresh insert"),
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
        assert!(matches!(
            db.rename_peer(&guid, "peer-1", "peer-2").await.unwrap(),
            super::RenamePeerOutcome::Renamed
        ));
        db.update_pk(&guid, "peer-2", &[9, 9], "info-2")
            .await
            .unwrap();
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
}
