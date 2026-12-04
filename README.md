# urea-back

Backend Go para Urea: una API REST en AWS Lambda + API Gateway HTTP, DynamoDB bajo demanda,
Cognito para identidad y un bucket S3 privado para fotos. El contrato OpenAPI vive en
[`api/openapi.yaml`](api/openapi.yaml); los tipos y handlers Go se generan desde ese archivo.

## Estructura

| Ruta | Responsabilidad |
|---|---|
| `api/` | Contrato HTTP OpenAPI y configuración de generación |
| `cmd/server/` | Servidor local con datos en memoria y autenticación de desarrollo |
| `cmd/lambda/` | Entrada de producción para Lambda |
| `cmd/seed/` | Carga inicial de flota en DynamoDB; requiere confirmación para AWS real |
| `internal/service/` | Reglas de negocio, independientes de AWS |
| `internal/store/` | Puerto de persistencia y adaptadores memoria/DynamoDB |
| `internal/auth/` | Autenticación de desarrollo y Cognito |
| `internal/photos/` | Fotos locales y URLs firmadas de S3 |
| `infra/` | Infraestructura CDK, pruebas de seguridad/coste y despliegue |
| `docs/` | Operación y despliegue |

## Desarrollo local

Requiere Go según `go.mod`, Docker y GNU Make (en Windows, Git Bash con `make`).

```sh
make run                 # API http://localhost:8080; memoria efímera y usuarios de demo
make dynamo-local        # DynamoDB Local en 127.0.0.1:8000
make run-dynamo          # API + DynamoDB Local con datos de demo
go test ./cmd/... ./internal/... # pruebas unitarias y de contrato del store
make check               # formato, vet, contrato generado, pruebas y govulncheck
```

La autenticación `dev`, los usuarios y los datos de demo son solo para desarrollo. El binario
Lambda de producción no incluye el store en memoria ni el login de desarrollo. No cargues datos
de demo en una cuenta AWS real.

## Persistencia y coste

La tabla usa `PAY_PER_REQUEST`, límites de capacidad, TTL de 7 días para telemetría, recuperación
a un punto en el tiempo y protección contra borrado. La flota se particiona por empresa; la
telemetría se mantiene en particiones separadas para que no consuma el límite de 10 GB de una
partición con índice local. Lambda usa por defecto la concurrencia disponible de la cuenta; una
reserva por función es opcional y requiere cuota suficiente. API Gateway aplica límites generales
y más estrictos al login.

Los límites reducen el riesgo de gasto, pero no fijan un máximo absoluto: presupuestos de AWS son
alertas y pueden retrasarse; almacenamiento/transferencia de S3 y otros servicios también pueden
generar cargos. Revisa [`docs/runbook.md`](docs/runbook.md) antes de desplegar.

## Verificación de infraestructura

```sh
cd infra
npm ci
npm run check
```

El despliegue es manual y usa OIDC desde GitHub Actions. Pasos, configuración inicial, controles
de acceso y restauración están en [`docs/runbook.md`](docs/runbook.md) y [`infra/README.md`](infra/README.md).
