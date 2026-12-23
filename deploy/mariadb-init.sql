-- Run once on the shared MariaDB as an admin:
--   mariadb -u root -p < mariadb-init.sql
-- Replace the password and the host pattern ('%' = any address; narrow it to
-- the Docker host's IP if you can).
--
-- The monitoring tables hold secrets (agent-port TLS key, host signing keys,
-- webhook URLs), so if the link to this server crosses an untrusted network,
-- enable TLS on the server, set MON_DB_TLS=true in .env (with MON_DB_CA for
-- a private-CA or self-signed DB certificate, or skip-verify to encrypt
-- without checking it), and uncomment the REQUIRE SSL line.

CREATE DATABASE IF NOT EXISTS monitoring CHARACTER SET utf8mb4 COLLATE utf8mb4_unicode_ci;
-- With a binary log the statements below would be stored there as they are,
-- password included. (On a replicated setup make the account on each server.)
-- Error 1227 here: this admin may not switch the binary log off. Delete this
-- line and the last one, or run the file as root.
SET SESSION sql_log_bin = 0;
CREATE USER IF NOT EXISTS 'monitoring'@'%' IDENTIFIED BY 'change-me';  -- same value as MON_DB_PASSWORD in .env
-- Only this database; the account cannot see other services' data.
-- DROP is for upgrades that rename a table (MariaDB asks for it on the old name).
GRANT SELECT, INSERT, UPDATE, DELETE, CREATE, ALTER, DROP, INDEX, REFERENCES ON monitoring.* TO 'monitoring'@'%';
-- Re-running this file also resets the password (CREATE USER IF NOT EXISTS
-- leaves an existing account alone).
ALTER USER 'monitoring'@'%' IDENTIFIED BY 'change-me';
-- ALTER USER 'monitoring'@'%' REQUIRE SSL;
FLUSH PRIVILEGES;
SET SESSION sql_log_bin = 1;
