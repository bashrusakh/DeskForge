package model

// DeviceDeployment is the pending identity deployment of one peer id: the
// stock client announces the UUID and public key it is about to register with
// before HBBS accepts the registration. There is exactly one row per peer id;
// a new deployment for the same id reuses the row instead of adding another.
//
// Unlike most models it does not embed IdModel. Id is the peer id, the
// externally meaningful identity with one row per value, so it keeps the `id`
// column name and a unique index; RowId is the internal surrogate primary key.
// Both are explicit because an embedded IdModel would put two Go fields on the
// same `id` column: the outer Id would shadow the embedded one, and IdModel
// helpers would silently read or write the wrong value.
//
// UuidHex is the canonical lower-case hex UUID and PkHex is the 32-byte
// Ed25519 public key as lower-case hex. TokenId is the device API token that
// requested the deployment. ExpiresAt and ConsumedAt are Unix seconds: a
// deployment is unconsumed while ConsumedAt is 0 and ExpiresAt is in the
// future.
type DeviceDeployment struct {
	RowId          uint   `json:"row_id" gorm:"primaryKey"`
	OrganizationId uint   `json:"organization_id" gorm:"column:organization_id;default:0;not null;index:idx_device_deployments_org"`
	Id             string `json:"id" gorm:"size:128;uniqueIndex;not null"`
	UuidHex        string `json:"uuid_hex" gorm:"size:128;default:'';not null"`
	PkHex          string `json:"pk_hex" gorm:"size:64;default:'';not null"`
	TokenId        uint   `json:"token_id" gorm:"default:0;not null;index"`
	ExpiresAt      int64  `json:"expires_at" gorm:"default:0;not null"`
	ConsumedAt     int64  `json:"consumed_at" gorm:"default:0;not null"`
	TimeModel
}

// DeviceDeployAnswer is the exact stock-client answer of one deployment
// request: one result code and nothing else.
type DeviceDeployAnswer struct {
	Result string `json:"result"`
}

// DeployReceiptV1MaxBytes is the maximum encoded length of one v1 deployment
// receipt.
const DeployReceiptV1MaxBytes = 142

// DeployConsumeAnswer is the exact v1 loopback answer of one deploy-consume
// request. Version must be 1. A grant carries only guid and receipt beside the
// allow flag.
type DeployConsumeAnswer struct {
	Version int    `json:"v"`
	Allow   bool   `json:"allow"`
	Guid    string `json:"guid,omitempty"`
	Receipt string `json:"receipt,omitempty"`
}
