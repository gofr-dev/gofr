$ErrorActionPreference = "Stop"

$repoRoot = Split-Path -Parent $PSScriptRoot
Set-Location $repoRoot

$env:DB_DIALECT = "postgres"
$env:DB_HOST = "127.0.0.1"
$env:DB_PORT = "5432"
$env:DB_USER = "postgres"
$env:DB_PASSWORD = "postgres"
$env:DB_NAME = "not_null_test"
$env:HTTP_PORT = "8000"

Write-Host "GoFr manual not-null test service: PostgreSQL 16 on http://localhost:8000"
go run ./manual-not-null
