-- 002_appconfig_unique: make app config version allocation race-proof (review M1-R-008).
--
-- app_configs had no uniqueness on the per-app version counter, so two concurrent
-- appconfig.Service.Set calls could both read MAX(version)+1 and both commit the same
-- version, which makes latest()/Rollback() ambiguous. The index below lets Set allocate
-- the next version inside one INSERT ... SELECT statement: the write lock serialises
-- concurrent allocators and any remaining duplicate is rejected by the index instead of
-- silently corrupting the history.
--
-- device_id is NULL for app-level values, so the indexed key uses COALESCE(device_id, '')
-- to keep the app-level scope and the per-device scopes distinct and to make NULL
-- comparable inside the unique key.

CREATE UNIQUE INDEX app_configs_version_unique ON app_configs(app_id, COALESCE(device_id,''), version);
