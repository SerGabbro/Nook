-- Shared spaces made by anyone: the people who manage a space (rename it,
-- choose its members, delete it). Administrators can always manage every
-- space; this flag is for everybody else. It implies can_write.
ALTER TABLE space_members ADD COLUMN can_manage INTEGER NOT NULL DEFAULT 0;

-- Receive links that collect into the Transfers inbox instead of a cloud
-- folder. Their files live in transfers/<transfer>/<file>, like a send
-- link's, and stay after the link closes until the owner saves them to the
-- cloud or deletes them. Links made before this column existed keep landing
-- in their target folder (inbox = 0).
ALTER TABLE transfers ADD COLUMN inbox INTEGER NOT NULL DEFAULT 0;
