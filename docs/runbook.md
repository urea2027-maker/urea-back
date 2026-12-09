# Runbook de urea-back

Guía para desarrollar, desplegar y operar el backend. El stack **no se ha desplegado** por este
repositorio; desplegar crea servicios AWS facturables y requiere aprobación explícita.

## Desarrollo local

Desde `back/`:

```sh
make run
```

Esto ejecuta la API en `http://localhost:8080` con datos en memoria y autenticación de desarrollo.
Para probar DynamoDB, en otra terminal ejecuta:

```sh
make dynamo-local
make run-dynamo
```

DynamoDB Local guarda los datos en memoria y los pierde al reiniciarse. El login de desarrollo y
los usuarios/datos demo nunca deben habilitarse en producción. Las pruebas usan adaptadores en
memoria y, si se define `DYNAMODB_ENDPOINT`, DynamoDB Local.

## Preparar el despliegue

### Configuración de AWS y GitHub

1. Elige la cuenta y región donde residirán API, usuarios, fotos y datos. Evita usar la cuenta root.
2. Haz bootstrap de CDK una vez por cuenta/región y revisa el `cdk diff` antes de crear recursos.
3. En GitHub, crea el environment `production` y exige aprobación de un revisor antes del deploy.
4. Configura OIDC con el proveedor `token.actions.githubusercontent.com` y audiencia
   `sts.amazonaws.com`. La plantilla del front crea el proveedor y un rol limitado a desplegar al
   bucket de la web; [`infra/github-deploy-role.yml`](../infra/github-deploy-role.yml) crea el rol
   del backend, cuya confianza permite solo `urea2027-maker/urea-back` y el environment `production`.
   No guardes access keys permanentes en GitHub. El rol de ejecución de CloudFormation del bootstrap
   CDK debe usar una política revisada y limitada a los servicios de este stack; no uses
   `AdministratorAccess` como política permanente.
5. Añade estas **variables**, no secretos, al environment `production`:

   | Variable | Valor |
   |---|---|
   | `AWS_ROLE_ARN` | ARN del rol OIDC de despliegue |
   | `AWS_REGION` | Región AWS del stack |
   | `FRONT_ORIGINS` | Orígenes exactos separados por coma; por ejemplo el host HTTPS del front y `capacitor://localhost` si se usa la app nativa |
   | `ALERT_EMAIL` | Correo operativo que recibirá avisos |
   | `MONTHLY_BUDGET_USD` | Opcional; presupuesto de alertas mensual, USD (por defecto `5`) |

   El rol necesita permisos de despliegue de CloudFormation/CDK y `iam:PassRole` limitado a los
   roles CDK de esta app. Usa políticas aprobadas por el equipo de AWS; no concedas `AdministratorAccess`
   como solución permanente.

6. Ejecuta manualmente **Deploy** en GitHub Actions y aprueba el environment. El workflow corre
   pruebas, compila el binario y despliega. Revisa primero el diff de CloudFormation si la cuenta
   requiere aprobación adicional.
7. Confirma el correo de SNS y guarda los outputs de CloudFormation: `ApiUrl`, `UserPoolId`,
   `UserPoolClientId`, `TableName` y `PhotosBucket`. Configura `VITE_API_URL` en el front con `ApiUrl`
   (sin barra final) y configura su flujo de autenticación con los IDs de Cognito.

Consulta [`infra/README.md`](../infra/README.md) para sintetizar y validar el stack sin desplegarlo.

### Alta inicial de usuarios

El auto-registro está desactivado intencionalmente. Un administrador autorizado debe crear cada
usuario en el User Pool correcto y asignar los atributos `custom:role` (`admin`, `maintenance` o
`driver`) y `custom:companyId` (slug de empresa). Comprueba esos atributos antes de habilitar la
cuenta: determinan autorización y aislamiento de datos.

Los teléfonos de WhatsApp son datos de perfil y se guardan en DynamoDB, nunca en variables `VITE_*`.
Los administradores gestionan usuarios desde **Administración → Gestión de usuarios**. El correo es
obligatorio: Cognito envía una invitación con contraseña temporal. El rol y la empresa se asignan desde
el servidor; el cliente no puede enviar ni cambiar `companyId`. Crear un conductor crea su cuenta y
perfil, pero no vehículo ni viaje: hay que completar esa asignación antes de que pueda operar.
El correo de acceso se define al crear la cuenta y queda de solo lectura en esta pantalla; cambiarlo
requiere un flujo separado de verificación de la nueva dirección.

Los perfiles se particionan por empresa con sort key `F#U#<Cognito sub>` e incluyen nombre, correo,
rol, fecha de registro, teléfono internacional en dígitos y referencia privada de foto. La foto se
sube como JPG/PNG de hasta 5 MiB y la API devuelve URLs firmadas temporales. El perfil DynamoDB es la
fuente de verdad del teléfono del conductor; el campo del registro `F#D#<sub>` se mantiene como
respaldo para datos antiguos. Los perfiles anteriores sin teléfono se muestran como no configurados;
actualízalos desde Gestión de usuarios y no asumas que el número legado es vigente. `GET /fleet`
devuelve los contactos de mantenimiento únicamente a administradores. El login también resuelve la
foto del perfil en una URL firmada temporal para el encabezado de la sesión.

Eliminar una cuenta deshabilita Cognito, elimina perfil y conductor activo cuando corresponde, pero
conserva órdenes y viajes históricos. No se puede eliminar la cuenta propia, el último administrador
ni un conductor con una orden de servicio activa.

El cliente de Cognito permite que el usuario cambie solo su foto, no el rol ni la empresa; estos
atributos se administran desde la sección de usuarios. Cognito envía una contraseña temporal durante
la invitación. En el primer inicio de sesión, la app
permite establecer la contraseña permanente al completar `NEW_PASSWORD_REQUIRED`; MFA todavía no
está implementado. No compartas contraseñas por correo, chat o tickets.

## Carga inicial de flota

Administración permite gestionar cuentas, registrar unidades caballo/carreta e emitir asignaciones
completas a conductores habilitados. El cargador sigue disponible para datos heredados, posiciones
iniciales, restauración y desarrollo local:

```sh
go run ./cmd/seed -endpoint http://localhost:8000 -table urea-local -company white-martins -demo -create-table
```

Para una flota real, prepara un archivo JSON conforme al cargador en `internal/seeddata/`, verifica
empresa/IDs antes de cargar y usa el endpoint/tabla correctos. `cmd/seed` exige `-yes` para escribir
en AWS real y no permite datos demo allí sin una opción explícita de riesgo. Sobrescribe elementos
con los mismos IDs: haz una copia y revisa la carga antes de usarla en una empresa activa.

## Operación y recuperación

- Revisa alarmas de errores/throttling de Lambda, 5xx de API y throttling de DynamoDB. Confirma que
  la suscripción SNS no esté pendiente.
- No configures `reservedConcurrency` hasta comprobar la cuota Lambda de la cuenta: AWS exige dejar
  al menos 10 ejecuciones sin reservar. Si la cuota lo permite, usa una reserva por función solo
  después de revisar métricas y presupuesto. API Gateway limita el tráfico general y el login por separado.
- DynamoDB tiene recuperación a un punto en el tiempo. Ante corrupción, restaura a una **tabla nueva**,
  valida los datos y cambia el stack/configuración de forma controlada. No sobrescribas la tabla
  original antes de comprobar la restauración.
- Tabla y bucket usan `RETAIN` y protección contra borrado. Borrar el stack no borra los datos, pero
  mantener recursos retenidos puede seguir costando. La eliminación requiere aprobación y un plan
  de retención/copia.
- CloudWatch conserva logs 30 días. No compartas logs públicamente; aunque la app omite tokens y
  cuerpos, pueden contener identificadores de solicitud/empresa/usuario y errores operativos.

## Costos y límites

Lambda, API HTTP y DynamoDB bajo demanda evitan servidores encendidos y capacidad provisionada. Aun
así, ningún presupuesto de AWS es un interruptor de gasto: los avisos pueden retrasarse y S3,
transferencia de datos, backups y solicitudes también pueden facturarse. Los topes de concurrencia y
capacidad de DynamoDB ayudan a contener ciertos picos, pero pueden causar throttling. Configura
alertas de facturación en AWS Billing además del budget del stack y revisa Cost Explorer durante el
MVP. Los precios dependen de región, volumen y elegibilidad de la cuenta.
