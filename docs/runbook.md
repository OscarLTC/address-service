# Runbook

Procedimientos de operación del servicio. Plano de datos: `cmd/resolver`. Plano de control: PostgreSQL + PostGIS, `cmd/control` y los comandos de datos.

## Publicar un snapshot nuevo

1. Construir el snapshot desde OSM, la numeración municipal (ADR 0007), el GPS de entrega oro (salvo la partición test) y las direcciones verificadas de la base:
   ```bash
   go run ./cmd/catastrofetch -out data/catastro/150122   # solo si hace falta actualizarla
   # -gps-plata (por defecto) suma las direcciones plata como anclas, nunca como verificadas
   go run ./cmd/snapshotbuild -out data/snapshot/lima.snap -catastro data/catastro/150122 \
     -gps data/private/golden_gps_v4.csv -gps-coherencia -db "$DATABASE_URL" \
     -lotes data/rangos/150116 -pueblos data/cofopri/150142,data/cofopri/150132,data/cofopri/150118,data/cofopri/150118-catastro
   ```
   `-pueblos` suma los lotes de COFOPRI de Villa El Salvador, San Juan de Lurigancho y Lurigancho (este último, formalización y catastro urbano), los distritos donde se decidió publicarlos.
2. Revisar el resultado antes de publicar. Comparar contra la versión anterior, por distrito, sobre la partición test del GPS de entrega:
   ```bash
   go run ./cmd/geoeval -snapshot data/snapshot/lima.snap -golden data/private/golden_gps_v3.csv -quality oro -split test      -html data/private/reportes/acierto_distritos.html
   ```
   No publicar si sube el error en AUTO_ACCEPT, si baja el acierto del distrito en foco o si baja mucho el número de calles o anclas. El reporte HTML muestra el mapa de acierto por distrito; solo lleva cifras agregadas.
3. Cargar la misma versión en la base, para que el admin y la base coincidan:
   ```bash
   go run ./cmd/dbload -snapshot data/snapshot/lima.snap
   ```
4. Copiar el archivo a la ruta que vigilan los resolvers. Cada uno lo recarga solo en menos de 30 s (`-reload-every`) o al recibir SIGHUP. El intercambio es atómico y no corta solicitudes.
5. Confirmar en cada instancia: `GET /readyz` devuelve el `dataset_version` nuevo.

**Guardar siempre la versión anterior** (por ejemplo `lima.snap.<versión>`): es el rollback.

## Medir el acierto por distrito

La medición usa validación cruzada en 5 pliegues: construye 5 snapshots, cada uno sin una quinta parte del GPS de entrega oro, y mide cada dirección con el snapshot que no la tiene. Tarda alrededor de 30 s y suma lo cargado en la base (pines, números, cuadras y calles).

- Desde el admin: página **Acierto** (`/admin/acierto.html`), botón **Medir ahora** (revisor o administrador). La página se refresca sola y muestra lo cargado por operadores desde la última medición.
- Desde la línea de comandos:
  ```bash
  go run ./cmd/accuracy -truth data/private/golden_gps_v3.csv -catastro data/catastro/150122 -db "$DATABASE_URL" -save
  ```
  Con `-rows data/private/…csv` deja el resultado fila por fila para revisar los errores. Ese archivo identifica direcciones de clientes: no sale de `data/private/`.

En la base solo quedan cifras por distrito (`accuracy_runs`, `accuracy_districts`, migración 0007). En una base creada antes de esa migración, aplicarla a mano:
```bash
psql "$DATABASE_URL" -f migrations/0007_medicion_de_acierto.sql
```
Medir después de cada snapshot publicado y después de una tanda de trabajo en el editor.

## Certificar un distrito

El servicio solo acepta sin revisión en los distritos de `data/config/certified_districts.json` (hoy, Miraflores). En los demás responde igual, pero lo que no está verificado va a revisión con `DISTRICT_NOT_CERTIFIED` (`UNVERIFIED` en el formato report). Las direcciones ya verificadas (GPS de entrega u operador) se aceptan en cualquier distrito.

Un distrito se certifica cuando cumple la meta de error en las dos mediciones:

1. Validación cruzada contra el GPS (página **Acierto** o `cmd/accuracy`), que se mide sin la certificación para ver el potencial de cada distrito.
2. Benchmark v2 con el **holdout** (el grupo que no se mira caso por caso), sin la certificación:
   ```bash
   go run ./cmd/benchgen -districts 150122,150140,150113,150141,150132
   go run ./cmd/benchmark -cases data/private/benchmark_v2/lima_v2.json -build-without-refs \
     -catastro data/catastro/150122 -db "$DATABASE_URL" -certified "" -concurrency 8 \
     -out data/private/benchmark_v2/resultados.json
   ```

   Para medir una capa de lotes no oficial (por ahora solo Surco), se descarga una copia y se agrega `-lotes`:
   ```bash
   go run ./cmd/lotesfetch -out data/lotes/150140
   go run ./cmd/benchmark ... -lotes data/lotes/150140
   ```
   El snapshot publicado no lleva esa capa mientras no se decida usar esa fuente con clientes.

   Los rangos de numeración por cuadra del Instituto Catastral de Lima (por ahora útiles en Lince) entran igual:
   ```bash
   go run ./cmd/iclfetch -rangos 150116
   go run ./cmd/accuracy ... -lotes data/rangos/150116
   ```
   Los rangos de Lince y `-gps-coherencia` están en el snapshot publicado desde `2026-12-31T024752Z`.

   La misma capa da el nombre y el trazo de las calles que OSM no tiene o tiene con otro nombre (modo medición; no usar en Miraflores, que ya tiene las vías de su municipalidad):
   ```bash
   go run ./cmd/iclfetch -vias 150140,150103
   go run ./cmd/accuracy ... -vias data/vias/150140,data/vias/150103
   ```

   Para medir las anclas de GPS confirmadas por la numeración de su calle, la verdad debe traer las candidatas (`gpsimport` las guarda por defecto) y se agrega `-gps-coherencia`:
   ```bash
   go run ./cmd/gpsimport -in data/private/emsd_gps_all.csv -out data/private/golden_gps_v4.csv
   go run ./cmd/accuracy -truth data/private/golden_gps_v4.csv -catastro data/catastro/150122 -gps-coherencia
   go run ./cmd/benchmark ... -truth data/private/golden_gps_v4.csv -gps-coherencia
   ```
   Con `-verdad-plata`, `accuracy` mide también contra las filas plata, apartándolas en su pliegue. Da más filas por distrito, pero su GPS es menos preciso y parte de los errores son de la verdad: sirve para comparar un distrito con Miraflores, no como acierto absoluto.

   `cmd/gpsdoors` compara cada regla con las puertas oficiales; hay que repetirlo antes de cambiar sus umbrales. Con `-sin-calle data/private/calles_no_encontradas.csv` lista los nombres de calle que el snapshot no tiene y la calle sobre la que caen sus entregas: sirve para cargar alias en el editor. `go run ./cmd/gpsalias -out data/private/alias_candidatos.csv` hace lo mismo con el resolver completo y deja solo los nombres cuyas entregas caen sobre una única calle. Antes de cargar un alias conviene ver si es un nombre pegado, con iniciales o recortado: el resolver ya los encuentra (`JOINED`, `ABBREVIATED`).

   Lo que la numeración no confirma va a la cola de puertas del admin (migración 0008), donde un operador lo confirma o lo rechaza mirando la calle:
   ```bash
   psql "$DATABASE_URL" -f migrations/0008_cola_de_puertas.sql   # una vez
   go run ./cmd/snapshotbuild -out data/snapshot/diag_cola.snap -gps data/private/golden_gps_v4.csv -gps-coherencia \
     -catastro data/catastro/150122 -db "$DATABASE_URL" -cola-puertas data/private/cola_puertas.csv
   ```
   El archivo se carga en el admin, en **Puertas de GPS → Cargar cola** (revisor o administrador). Reemplaza las puertas pendientes de los distritos que trae y no vuelve a preguntar por las ya decididas. Hay que construirlo con las mismas capas que el snapshot publicado: una capa de más ubica números que el publicado no tendrá. Las decisiones se aplican solas en cualquier snapshot construido con `-db` y `-gps`: la puerta confirmada entra como `GPS_ENTREGA_CONFIRMADO` y la rechazada no entra. Como la decisión vale para la fila de GPS de esa puerta, la medición sigue apartando esa fila en su partición o en su pliegue.

   Para medir las direcciones de manzana y lote con los lotes de COFOPRI (por ahora útiles en Villa El Salvador y San Juan de Lurigancho):
   ```bash
   go run ./cmd/cofoprifetch -ubigeo 150142
   # catastro urbano de COFOPRI (manzana y lote municipal): queda en data/cofopri/150118-catastro
   go run ./cmd/cofoprifetch -catastro -ubigeo 150118
   go run ./cmd/accuracy ... -pueblos data/cofopri/150142,data/cofopri/150132
   ```
   `accuracy` solo mide filas oro, y casi no hay de manzana y lote. La ruta de lotes se mide aparte, contra el GPS oro y plata:
   ```bash
   go run ./cmd/snapshotbuild -out data/snapshot/diag_pueblos.snap -pueblos data/cofopri/150142,data/cofopri/150132
   go run ./cmd/lotseval -snapshot data/snapshot/diag_pueblos.snap -lejos data/private/lotes_lejos.csv -sin-ubicar data/private/lotes_sin_ubicar.csv
   ```
   El snapshot publicado lleva `-pueblos` con Villa El Salvador, San Juan de Lurigancho y Lurigancho (con su catastro urbano); los demás distritos siguen en medición.

   Barranco y el Cercado se miden igual, con los datos del Instituto Catastral de Lima (`cmd/accuracy` también acepta `-lotes`):
   ```bash
   go run ./cmd/iclfetch -out data/lotes
   go run ./cmd/snapshotbuild -out data/snapshot/diag.snap -catastro data/catastro/150122 -lotes data/lotes/150104,data/lotes/150101
   ```

Después se agrega a la lista con la fecha y la evidencia, se reinician el resolver y el admin (la lista se lee al arrancar) y se vuelve a correr el benchmark con la certificación.

## Rollback de snapshot

1. Copiar la versión anterior sobre la ruta vigilada. El resolver la recarga sola.
2. Confirmar `GET /readyz` en cada instancia.
3. Volver a cargar esa misma versión en la base (`cmd/dbload`). El admin no arranca si la base y su snapshot difieren.

Los ids de calle son estables entre versiones, así que las direcciones verificadas siguen apuntando a su calle después de un rollback.

## Degradación controlada

| Síntoma | Qué pasa | Qué hacer |
|---|---|---|
| El resolver arranca sin snapshot | `/readyz` responde 503 y `/v1/geocode` también; `/v1/normalize` sigue funcionando | No enviarle tráfico (readiness). Restaurar el archivo del snapshot |
| Falla la recarga de un snapshot | Se mantiene la versión anterior y queda un log `recarga del snapshot fallida` | Revisar el archivo (formato, versión) y volver a publicar |
| La base de datos no responde | El resolver no se entera (no la usa por request). El admin y la importación de CSV fallan | Restaurar la base; el servicio de resolución sigue |
| Buffer de eventos lleno | Se descartan eventos, nunca se bloquea una respuesta; se cuenta en el log de apagado | Revisar el disco o el destino de los eventos |
| Picos de un cliente | Responde 429 con `Retry-After` según su límite (`-rate`) | Ajustar el límite por cliente o escalar instancias |

## Señales a vigilar (`/metrics`)

- `addrsvc_request_duration_ms` por ruta: p95 de `geocode` por debajo de 20 ms y un lote de 1,000 por debajo de 300 ms.
- `addrsvc_requests_total{code="5xx"}`: debe ser 0.
- `addrsvc_decisions_total`: la proporción de `REVIEW` y `AUTO_ACCEPT` por versión de snapshot. Un salto brusco tras publicar es motivo de rollback.

## Incidente: una coordenada aceptada estaba mal

1. Identificar la versión (`dataset_version` en la respuesta o en el evento) y el `external_id`.
2. Si la dirección ya está verificada, corregirla en el admin: el pin nuevo es otra observación y la anterior queda en la auditoría.
3. Si el error viene de una regla o de un ancla de OSM, agregar el caso a `testdata/` o al dataset de oro, corregir, y medir con `goldeneval` y `geoeval` antes de publicar.
4. Si afecta a muchas direcciones, hacer rollback del snapshot mientras se corrige.

## Datos personales (Ley 29733)

- Los eventos de resolución y los logs no guardan el texto de la dirección.
- Las muestras reales viven solo en `data/private/` (no versionado). El hook de pre-commit (`scripts/install_hooks.sh`) bloquea fragmentos de la muestra en los commits.
- Las consultas a producción (`private/*.sql`) no extraen nombres, documentos, teléfonos ni correos, y enmascaran secuencias largas de dígitos en el texto libre.
