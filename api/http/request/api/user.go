package api

/*
*

	message LoginRequest {
	  string username = 1;
	  bytes password = 2;
	  string my_id = 4;
	  string my_name = 5;
	  OptionMessage option = 6;
	  oneof union {
	    FileTransfer file_transfer = 7;
	    PortForward port_forward = 8;
	  }
	  bool video_ack_required = 9;
	  uint64 session_id = 10;
	  string version = 11;
	  OSLogin os_login = 12;
	  string my_platform = 13;
	  bytes hwid = 14;
	}
*/

type DeviceInfoInLogin struct {
	Name string `json:"name" label:"name"`
	Os   string `json:"os" label:"os"`
	Type string `json:"type" label:"type"`
}

type LoginForm struct {
	AutoLogin  bool              `json:"autoLogin" label:""`
	DeviceInfo DeviceInfoInLogin `json:"deviceInfo" label:""`
	Id         string            `json:"id"  label:"id"`
	Type       string            `json:"type"  label:"type"`
	Uuid       string            `json:"uuid"  label:"uuid"`
	Username   string            `json:"username" validate:"required,gte=2,lte=32" label:""`
	Password   string            `json:"password,omitempty" validate:"gte=4,lte=32" label:""`
	TfaCode    string            `json:"tfaCode,omitempty"`
	Secret     string            `json:"secret,omitempty"`
}

// LoginRequest documents the alternative wire forms accepted by LoginForm.
// Swagger 2.0 cannot express conditional required properties; the controller
// validates password credentials and second-factor proofs on separate paths.
type LoginRequest struct {
	AutoLogin  bool              `json:"autoLogin"`
	DeviceInfo DeviceInfoInLogin `json:"deviceInfo"`
	Id         string            `json:"id"`
	Type       string            `json:"type" description:"account (or omitted) for password login; email_code or tfa_code for second-factor completion"`
	Uuid       string            `json:"uuid"`
	Username   string            `json:"username" minLength:"2" maxLength:"32" description:"Required for password login only"`
	Password   string            `json:"password" minLength:"4" maxLength:"32" description:"Required for password login only"`
	TfaCode    string            `json:"tfaCode" description:"Required for second-factor completion; authenticator or recovery code"`
	Secret     string            `json:"secret" description:"Required for second-factor completion; opaque first-factor challenge"`
}

type UserListQuery struct {
	Page       uint   `json:"page" form:"page" validate:"required" label:""`
	PageSize   uint   `json:"pageSize" form:"pageSize" validate:"required" label:""`
	Status     int    `json:"status" form:"status" label:""`
	Accessible string `json:"accessible" form:"accessible"`
}

type PeerListQuery struct {
	Page       uint   `json:"page" form:"page" validate:"required" label:""`
	PageSize   uint   `json:"pageSize" form:"pageSize" validate:"required" label:""`
	Status     int    `json:"status" form:"status" label:""`
	Accessible string `json:"accessible" form:"accessible"`
}
