// Package admin holds the administrator-only API: user accounts, shared
// spaces and their members, the audit log views and system information.
// Administrators manage accounts and spaces here but get no access to the
// files in them. Two handlers serve every signed-in user: their own audit
// entries and the "disk almost full" flag.
package admin
