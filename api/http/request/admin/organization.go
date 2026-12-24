package admin

type OrganizationCreateForm struct {
	Name      string `json:"name"`
	SeatLimit int    `json:"seat_limit"`
}

// OrganizationUpdateForm carries optional updates; pointers distinguish an
// omitted field from an explicit zero value. Unknown fields (including an
// injected organization_id) are ignored by JSON binding.
type OrganizationUpdateForm struct {
	Id        uint    `json:"id"`
	Name      *string `json:"name"`
	SeatLimit *int    `json:"seat_limit"`
	Status    *int    `json:"status"`
}

type OrganizationDisableForm struct {
	Id uint `json:"id"`
}

type OrganizationQuery struct {
	PageQuery
}
