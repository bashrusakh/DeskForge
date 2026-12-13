package admin

import (
	"errors"

	"gorm.io/gorm/clause"
)

// SortQuery is opt-in. Client input is never used as an SQL expression.
type SortQuery struct {
	SortBy    string `form:"sort_by"`
	SortOrder string `form:"sort_order"`
}

type SortedPageQuery struct {
	PageQuery
	SortQuery
}

func (q SortQuery) resolve(allowed map[string]string, defaultColumn, tieColumn string) (clause.OrderBy, error) {
	column := defaultColumn
	if q.SortBy != "" {
		var ok bool
		column, ok = allowed[q.SortBy]
		if !ok {
			return clause.OrderBy{}, errors.New("unsupported sort_by")
		}
	} else if q.SortOrder != "" {
		return clause.OrderBy{}, errors.New("sort_order requires sort_by")
	}
	desc := false
	switch q.SortOrder {
	case "", "asc":
	case "desc":
		desc = true
	default:
		return clause.OrderBy{}, errors.New("unsupported sort_order")
	}
	columns := []clause.OrderByColumn{{Column: clause.Column{Name: column}, Desc: desc}}
	if column != tieColumn {
		columns = append(columns, clause.OrderByColumn{Column: clause.Column{Name: tieColumn}})
	}
	return clause.OrderBy{Columns: columns}, nil
}

func (q SortQuery) UserOrder() (clause.OrderBy, error) {
	return q.resolve(map[string]string{
		"username": "username", "nickname": "nickname", "created_at": "created_at",
	}, "username", "id")
}

func (q SortQuery) GroupOrder() (clause.OrderBy, error) {
	return q.resolve(map[string]string{"name": "name"}, "name", "id")
}

func (q SortQuery) PeerOrder() (clause.OrderBy, error) {
	// Peer ID is a string identifier, not a numeric quantity.
	return q.resolve(map[string]string{
		"id": "id", "hostname": "hostname", "last_online_time": "last_online_time", "created_at": "created_at",
	}, "row_id", "row_id")
}
