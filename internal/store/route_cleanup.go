package store

import (
	"database/sql"
	"fmt"
)

func routeIDsForChannels(tx *sql.Tx, query string, args ...any) ([]int64, error) {
	rows, err := tx.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("list affected routes: %w", err)
	}
	defer rows.Close()

	routeIDs := make([]int64, 0)
	for rows.Next() {
		var routeID int64
		if err := rows.Scan(&routeID); err != nil {
			return nil, fmt.Errorf("scan affected route: %w", err)
		}
		routeIDs = append(routeIDs, routeID)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read affected routes: %w", err)
	}
	return routeIDs, nil
}

func deleteRoutesIfEmpty(tx *sql.Tx, routeIDs []int64) error {
	for _, routeID := range routeIDs {
		if _, err := tx.Exec(`DELETE FROM routes
			WHERE id = ? AND NOT EXISTS (SELECT 1 FROM route_members WHERE route_id = ?)`,
			routeID, routeID); err != nil {
			return fmt.Errorf("delete empty route %d: %w", routeID, err)
		}
	}
	return nil
}
