use hbb_common::{bail, log, ResultType};
use sqlx::{
    sqlite::{SqliteConnectOptions, SqlitePoolOptions},
    ConnectOptions, Row, SqlitePool,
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

    pub async fn insert_peer(
        &self,
        id: &str,
        uuid: &[u8],
        pk: &[u8],
        info: &str,
    ) -> ResultType<Vec<u8>> {
        let guid = uuid::Uuid::new_v4().as_bytes().to_vec();
        let mut conn = self.pool.acquire().await?;
        sqlx::query("insert into peer(guid, id, uuid, pk, info) values(?, ?, ?, ?, ?)")
            .bind(&guid)
            .bind(id)
            .bind(uuid)
            .bind(pk)
            .bind(info)
            .execute(&mut *conn)
            .await?;
        Ok(guid)
    }

    pub async fn update_pk(
        &self,
        guid: &Vec<u8>,
        id: &str,
        pk: &[u8],
        info: &str,
    ) -> ResultType<()> {
        let mut conn = self.pool.acquire().await?;
        sqlx::query("update peer set id=?, pk=?, info=? where guid=?")
            .bind(id)
            .bind(pk)
            .bind(info)
            .bind(guid)
            .execute(&mut *conn)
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
        let guid = db
            .insert_peer("peer-1", &[1, 2, 3], &[4, 5], "info-1")
            .await
            .unwrap();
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
}
