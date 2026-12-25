package models

// VKAccount is a connected VK user account linked through the VK mini-app.
type VKAccount struct {
	UserID     int64  `db:"user_id"`     // application user ID
	VKUserID   int64  `db:"vk_user_id"`  // VK user ID from signed launch params
	Name       string `db:"name"`        // display name
	GroupsJSON string `db:"groups_json"` // cached admin communities JSON (Bridge groups.get)
	OwnerID    *int64 `db:"owner_id"`    // selected community for live streams (negative), NULL if not selected
	CreatedAt  int64  `db:"created_at"`
	UpdatedAt  int64  `db:"updated_at"`
}
