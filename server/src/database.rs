use hbb_common::{log, ResultType};
use sqlx::{
    sqlite::{SqliteConnectOptions, SqlitePoolOptions},
    ConnectOptions, Row, SqlitePool,
};
use std::str::FromStr;

#[derive(Clone)]
pub struct Database {
    pool: SqlitePool,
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
        if !std::path::Path::new(url).exists() {
            std::fs::File::create(url).ok();
        }
        let n: usize = std::env::var("MAX_DATABASE_CONNECTIONS")
            .unwrap_or_else(|_| "1".to_owned())
            .parse()
            .unwrap_or(1);
        let n = u32::try_from(n).unwrap_or(u32::MAX).max(1);
        log::debug!("MAX_DATABASE_CONNECTIONS={}", n);
        let mut opt = SqliteConnectOptions::from_str(url)?;
        opt.log_statements(log::LevelFilter::Debug);
        let pool = SqlitePoolOptions::new()
            .max_connections(n)
            .connect_with(opt)
            .await?;
        let db = Database { pool };
        db.create_tables().await?;
        Ok(db)
    }

    async fn create_tables(&self) -> ResultType<()> {
        let mut conn = self.pool.acquire().await?;
        sqlx::query(
            "
            create table if not exists peer (
                guid blob primary key not null,
                id varchar(100) not null,
                uuid blob not null,
                pk blob not null,
                created_at datetime not null default(current_timestamp),
                user blob,
                status tinyint,
                note varchar(300),
                info text not null
            ) without rowid;
            create unique index if not exists index_peer_id on peer (id);
            create index if not exists index_peer_user on peer (user);
            create index if not exists index_peer_created_at on peer (created_at);
            create index if not exists index_peer_status on peer (status);
        ",
        )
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
        drop(db);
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
}
