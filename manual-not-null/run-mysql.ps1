$ErrorActionPreference = "Stop"

$repoRoot = Split-Path -Parent $PSScriptRoot
Set-Location $repoRoot

$env:DB_DIALECT = "mysql"
$env:DB_HOST = "127.0.0.1"
$env:DB_PORT = "3306"
$env:DB_USER = "root"
$env:DB_PASSWORD = "root123"
$env:DB_NAME = "not_null_test"
$env:HTTP_PORT = "8000"

Write-Host "GoFr manual not-null test service: MySQL 8 on http://localhost:8000"
go run ./manual-not-null
