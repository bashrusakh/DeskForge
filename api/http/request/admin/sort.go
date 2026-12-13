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

func (q SortQuery) AddressBookOrder() (clause.OrderBy, error) {
	return q.resolve(map[string]string{"alias": "alias", "id": "id", "hostname": "hostname"}, "alias", "row_id")
}

func (q SortQuery) TagOrder() (clause.OrderBy, error) {
	return q.resolve(map[string]string{"name": "name"}, "name", "id")
}

// CollectionOrder qualifies columns because an owner-name sort joins the user table.
// Personal collections have no owner column in the UI and reject that sort.
func (q SortQuery) CollectionOrder(allowOwner bool) (clause.OrderBy, error) {
	allowed := map[string]string{"name": "name", "created_at": "created_at"}
	if allowOwner {
		allowed["owner"] = "username"
	}
	order, err := q.resolve(allowed, "name", "id")
	if err != nil {
		return order, err
	}
	for i := range order.Columns {
		order.Columns[i].Column.Table = clause.CurrentTable
		if q.SortBy == "owner" && i == 0 {
			order.Columns[i].Column.Table = "sort_owner"
		}
	}
	return order, nil
}

// ShareRecordOrder allows the computed absolute expiry only on share lists.
func (q SortQuery) ShareRecordOrder() (clause.OrderBy, error) {
	if q.SortBy == "expires_at" {
		return q.resolve(map[string]string{"expires_at": "expires_at"}, "created_at", "id")
	}
	return q.HistoryOrder(false, false)
}

func (q SortQuery) HistoryOrder(allowClose, allowExpiry bool) (clause.OrderBy, error) {
	allowed := map[string]string{"created_at": "created_at"}
	if allowClose {
		allowed["close_time"] = "close_time"
	}
	if allowExpiry {
		allowed["expired_at"] = "expired_at"
	}
	if q.SortBy == "" && q.SortOrder == "" {
		q.SortBy = "created_at"
		q.SortOrder = "desc"
	}
	return q.resolve(allowed, "created_at", "id")
}
