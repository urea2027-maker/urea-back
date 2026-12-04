# Infraestructura AWS

El stack CDK de TypeScript despliega `UreaBack`: API Gateway HTTP + Lambda Go arm64, DynamoDB,
Cognito, S3 privado, alarmas y AWS Budget. No crea instancias, NAT Gateway ni una VPC. El stack
no se despliega automáticamente; el workflow está limitado a ejecución manual.

## Antes de desplegar

1. Instala Go (versión de `go.mod`), Node.js 22, AWS CLI y CDK v2.
2. Configura una cuenta y región de AWS con permisos de despliegue. No uses la cuenta root ni guardes
   claves AWS en el repositorio.
3. Construye el ejecutable Linux/arm64 desde `back/`:

   ```sh
   make lambda
   ```

4. Instala dependencias y sintetiza el stack. Sustituye los valores de ejemplo por tus orígenes
   reales; cada origen debe ser exacto, HTTPS excepto localhost, y nunca `*`.

   ```sh
   cd infra
   npm ci
   npx cdk synth UreaBack \
     -c frontOrigins='https://app.example.com,capacitor://localhost' \
     -c alertEmail='ops@example.com' \
     -c monthlyBudgetUsd=5
   ```

La cuenta necesita el bootstrap de CDK una sola vez por región. Revisa el resultado de `cdk diff`
antes de cualquier despliegue. El workflow de GitHub ejecuta `cdk deploy` manualmente usando OIDC;
no despliegues desde CI en cada push.

## Recuperar un despliegue fallido con recursos retenidos

Si `UreaBack` termina en `ROLLBACK_COMPLETE`, no vuelvas a ejecutar `Deploy` directamente. El
workflow manual `Recover retained backend resources` comprueba cuenta, estado e IDs de DynamoDB,
S3 y Cognito, elimina solo el registro fallido de CloudFormation, crea un destino temporal e importa
esos tres recursos. Luego reconcilia primero los recursos de datos, espera la propagación de cambios
de Cognito y despliega la API. Los recursos importados y sus datos se conservan; no borres
manualmente la tabla, el bucket ni el User Pool. Ejecuta la recuperación solo cuando los tres
recursos estén en `DELETE_SKIPPED` y el mapping haya sido verificado.

El rol OIDC del backend está definido en [`github-deploy-role.yml`](github-deploy-role.yml). Confía
solo en `urea-back` dentro del environment `production` y puede asumir los roles CDK estándar de
esta cuenta/región. El proveedor OIDC de GitHub se crea primero con la plantilla de despliegue del
front. Antes del bootstrap, crea `UreaBackCdkExecutionIamPolicy` con
[`cdk-iam-execution-policy.yml`](cdk-iam-execution-policy.yml). Usa esa política junto con
`PowerUserAccess` para la ejecución de CloudFormation: IAM queda limitado a roles `UreaBack*` y el
paso de roles solo a Lambda, aunque `PowerUserAccess` sigue permitiendo crear otros servicios AWS.
Mantén el workflow manual, el environment restringido a `main` y no uses `AdministratorAccess`
como política permanente.

## Parámetros de contexto

| Parámetro | Requerido | Predeterminado | Uso |
|---|---:|---:|---|
| `frontOrigins` | Sí | — | Lista separada por comas de orígenes exactos del front, incluidos los shells móviles usados |
| `alertEmail` | Sí | — | Correo de alarmas y presupuesto; confirma la suscripción SNS tras desplegar |
| `monthlyBudgetUsd` | No | `5` | Umbral de alertas del presupuesto mensual (USD) |
| `reservedConcurrency` | No | sin reserva | Reserva opcional por función; configúrala solo si la cuota deja al menos 10 ejecuciones sin reservar |

Los topes de API Gateway y DynamoDB están definidos en `lib/urea-back-stack.ts`; la cuota de
concurrencia de la cuenta sigue aplicando cuando no se reserva concurrencia para la función. AWS
exige mantener al menos 10 ejecuciones sin reservar, así que una reserva requiere cuota de cuenta
suficiente. El presupuesto manda avisos, no detiene servicios ni garantiza un tope de facturación.
Los límites de tráfico y capacidad pueden causar respuestas `429`/throttling al alcanzarse.

## Protección de datos y cambios

- DynamoDB está en modo bajo demanda, con topes de lectura/escritura, TTL de telemetría, point-in-
  time recovery y protección contra borrado. La tabla usa `RETAIN`.
- S3 bloquea acceso público, exige TLS, cifra con claves administradas por S3 y retiene el bucket.
- Cognito bloquea el auto-registro; solo un administrador aprovisiona usuarios. El cliente puede
  actualizar correo y nombre; foto, `role` y `companyId` siguen siendo de solo lectura.
- El rol Lambda limita acciones y recursos a la tabla, su índice y el bucket del stack.
- Los logs de API expiran tras 30 días. No se registran contraseñas, tokens ni cuerpos HTTP.

`RETAIN` significa que borrar el stack no elimina tabla ni fotos: pueden seguir generando coste.
No desactives protección ni borres esos recursos hasta confirmar una copia y autorización del
responsable de datos.

## Pruebas

```sh
npm run check
npm run synth -- -c frontOrigins='https://app.example.com' -c alertEmail='ops@example.com'
```

Las pruebas verifican el contrato de claves DynamoDB, permisos IAM, CORS, Cognito, límites de
coste y recursos retenidos, sin crear recursos AWS.
