// Package project is the product: a user's own projects. The plan limits how many there
// can be, and whether they can be exported.
package project

import "time"

// Project belongs to one user.
type Project struct {
	ID        uint `gorm:"primaryKey"`
	CreatedAt time.Time
	UpdatedAt time.Time
	OwnerID   uint   `gorm:"not null;index"`
	Name      string `gorm:"size:120;not null"`
}

// Usage counts a user's projects. Changing its row first makes concurrent requests of one
// user wait for each other, which counting the projects would not.
type Usage struct {
	OwnerID  uint  `gorm:"primaryKey;autoIncrement:false"`
	Projects int64 `gorm:"not null"`
}

// TableName returns the table's name.
func (Usage) TableName() string { return "project_usage" }
