-- Attachments by reference: a file kept in another Pocket app (Files, Photos, Documents), picked
-- through Pocket Core. uri = its pocket:// address, link = where it opens, app = the app's name.
-- Nothing is stored here for those (path stays empty) and nothing goes into CalDAV.
ALTER TABLE attachments ADD COLUMN uri TEXT NOT NULL DEFAULT '';
ALTER TABLE attachments ADD COLUMN link TEXT NOT NULL DEFAULT '';
ALTER TABLE attachments ADD COLUMN app TEXT NOT NULL DEFAULT '';
