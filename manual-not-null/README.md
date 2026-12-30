# Manual PUT `not_null` test

From the repository root, start both databases:

```powershell
docker compose -f .\manual-not-null\docker-compose.yml up -d
```

Wait until both containers are healthy enough to accept connections, then run one service script in a separate PowerShell window:

```powershell
& .\manual-not-null\run-mysql.ps1
# or
& .\manual-not-null\run-postgres.ps1
```

The API is available at `http://localhost:8000/users/1`.

Use the following request bodies with `curl.exe`:

```powershell
# Success: all fields are present.
curl.exe -i -X PUT http://localhost:8000/users/1 -H "Content-Type: application/json" -d '{"name":"Alice","active":true,"createdAt":"2026-01-01T00:00:00Z"}'

# Rejected: active is omitted.
curl.exe -i -X PUT http://localhost:8000/users/1 -H "Content-Type: application/json" -d '{"name":"Alice","createdAt":"2026-01-01T00:00:00Z"}'

# Rejected: createdAt is omitted.
curl.exe -i -X PUT http://localhost:8000/users/1 -H "Content-Type: application/json" -d '{"name":"Alice","active":true}'

# Rejected: active is null.
curl.exe -i -X PUT http://localhost:8000/users/1 -H "Content-Type: application/json" -d '{"name":"Alice","active":null,"createdAt":"2026-01-01T00:00:00Z"}'

# Success: explicitly sent zero values are valid.
curl.exe -i -X PUT http://localhost:8000/users/1 -H "Content-Type: application/json" -d '{"name":"","active":false,"createdAt":"2026-01-01T00:00:00Z"}'

# Repeat this body at least 50 times; every response should be 200.
curl.exe -i -X PUT http://localhost:8000/users/1 -H "Content-Type: application/json" -d '{"Name":"CaseTest","name":null,"active":false,"createdAt":"2026-01-01T00:00:00Z"}'
```

To inspect the stored row:

```powershell
docker exec gofr-not-null-mysql mysql -uroot -proot123 not_null_test -e "SELECT * FROM manual_users;"
docker exec gofr-not-null-postgres psql -U postgres -d not_null_test -c "SELECT * FROM manual_users;"
```

The database containers use named volumes. If you need to rerun initialization from scratch, remove only this test stack's volumes:

```powershell
docker compose -f .\manual-not-null\docker-compose.yml down -v
```
