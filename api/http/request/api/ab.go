package api

// AddressBookPeerQuery is the native address-book peer page request. Zero
// values keep the historical first page of 1000 peers.
type AddressBookPeerQuery struct {
	Current  uint `json:"current" form:"current"`
	PageSize uint `json:"pageSize" form:"pageSize"`
}
