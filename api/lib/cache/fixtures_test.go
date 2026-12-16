package cache

// Shared JSON fixtures used by the file and redis cache tests.

type r struct {
	A string `json:"a"`
	B string `json:"b"`
	R *rr    `json:"r"`
}

type rr struct {
	AA string `json:"aa"`
	BB string `json:"bb"`
}
