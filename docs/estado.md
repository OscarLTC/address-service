# Estado del plan

Corte: 2026-12-12. Referencia: `docs/plan.md`.

## Resumen

El MVP está construido de punta a punta en su versión inicial: normalizador, resolver, API, cola de revisión con mapa y ciclo de verificación. El error real está medido contra el GPS de entrega de producción (ADR 0005). **El trabajo va por distritos y el foco actual es Miraflores.** En Miraflores, AUTO_ACCEPT sigue sin errores con datos nuevos, pero ACCEPT_FLAGGED pasó de fallar en el 3.6 % al 15.4 % (medición del 2026-12-12). **Vuelve a haber trabajo de código antes de las decisiones de la Fase 0**, además de las decisiones mismas y de operadores reales. El resto de Lima está medido como referencia para cuando se abra el siguiente distrito.

| Fase | Estado | Compuerta |
|---|---|---|
| F0 Línea base y decisiones | Parcial | **Bloqueada**: faltan decisiones de negocio |
| F1 Normalizador y dataset de oro | Hecha (v0.9.0) | G1 cumplida en sintético (99.2 %); en real, 75.6 % en test sobre 45 filas con etiquetas sin revisión humana completa |
| F2 Datos, snapshot y resolver | Hecha (v0) | Miraflores (foco), con validación cruzada sobre 612 direcciones y el catastro municipal: 90.8 % se resuelve bien sin revisión; de lo que pasa sin revisión (91.0 %) acierta el 99.8 %. **Falta fijar el error máximo** (F0) |
| F3 Admin y verificación | Hecha (v0), con editor de calles y guía de operadores | Pendiente de operadores reales |
| F4 Plataforma y observabilidad | Mayormente hecha | Falta despliegue en la nube elegida y la prueba de carga allí |
| F5 Sombra y piloto | Herramientas de calibración listas (`geoeval`) | Requiere F0 y tráfico real |

## Hecho

- **Normalizador:** 125 casos de prueba. Probado con datos reales de una operación: 600 direcciones perfiladas y 200 etiquetadas. Campos `number` y `reference`. Convenciones en `docs/convenciones-etiquetado.md`.
- **Datos:**
  - OSM: 50 distritos, 30,870 calles (homónimas separadas, ids estables), 15,794 anclas y 1,860 áreas.
  - PostGIS con el esquema del plano de control (migraciones 0001-0005).
- **Resolver:** match exacto, por alias, fonético y aproximado; desempate de homónimas; interpolación por paridad; decisión por riesgo; direcciones verificadas. Unos 33 µs por dirección.
- **API:**
  - `/v1/normalize`, `/v1/geocode` y `/v1/geocode/batch` (1,000 direcciones en ~22 ms).
  - API keys con límite por cliente, `/readyz` y `/metrics`.
  - Eventos sin datos personales y recarga del snapshot en caliente.
  - OpenAPI v0 e imagen Docker de 15.6 MB.
- **Admin:**
  - Importación de CSV con el resultado por fila; la cola se prioriza por frecuencia.
  - Mapa con calles candidatas; validaciones del pin; observaciones inmutables y auditoría.
  - Exportación de lo verificado.
  - Promoción de alias con confirmaciones independientes.
- **Editor de calles** (migración 0006): cuadras numeradas, números de puerta y calles trazadas a mano; se ven y se quitan al instante y entran al snapshot con `-db`. Modelo de cuadras entre cruces, con numeración deducida de calles paralelas.
- **Alertas del pin:** fuera del distrito, lejos de la calle elegida y lejos de donde los números vecinos ubican el suyo. Guía de criterio en `docs/guia-operadores.md`.
- **Auditoría contra GPS:** importar un CSV con coordenada de referencia manda a la cola los AUTO_ACCEPT fuera de umbral.
- **Ciclo cerrado:** una dirección en REVIEW, resuelta por un operador, pasa a AUTO_ACCEPT en el snapshot siguiente. Verificado de punta a punta.
- **Verdad de coordenadas:** GPS de entrega de producción importado (ADR 0005) en dos periodos, de julio a diciembre de 2026: 2,048 direcciones oro y 20,000 plata. `geoeval` mide el error por decisión, precisión y flag, la calibración del score y la curva riesgo-cobertura; `anchoreval` mide la ubicación reservando anclas.
- **Calidad:** CI con formato, `vet`, pruebas (incluida la integración con PostGIS), compuerta del dataset de oro y construcción de la imagen. Hook de pre-commit contra fugas de la muestra real.

## Medición contra GPS de entrega (2026-12-12)

Segundo periodo de GPS de entrega: del 2026-10-15 al 2026-12-12, 63,649 entregas (el primero tenía 9,209 en 90 días). `gpsimport` da 1,660 direcciones oro y 19,003 plata (`data/private/golden_gps_v3_nuevo.csv`). Con los dos periodos juntos: 2,048 oro (`golden_gps_v3.csv`). El mismo `gpsimport` sobre el primer periodo reproduce exactamente las 301 oro de antes.

### Miraflores (foco actual)

`go run ./cmd/geoeval -golden data/private/golden_gps_v3_nuevo_miraflores.csv -quality oro -split all` (251 direcciones oro; mismo snapshot del 2026-10-16):

| Decisión | Filas | Mediana | p90 | Error según umbral | Antes (2026-10-24) |
|---|---:|---:|---:|---:|---:|
| AUTO_ACCEPT | 23 | 20 m | 29 m | 0.0 % | 0.0 % |
| ACCEPT_FLAGGED | 141 | 21 m | 69 m | 16.3 % | 5.2 % |
| REVIEW | 87 | 188 m | 1128 m | 50.0 % | 44.4 % |

| Se acepta sin revisión | Cobertura | Error según umbral |
|---|---:|---:|
| Solo AUTO_ACCEPT | 9.2 % | 0.0 % |
| AUTO_ACCEPT y ACCEPT_FLAGGED | 65.3 % | 14.0 % |

- En la partición test (79 filas, nunca usadas como anclas): 0 % en AUTO_ACCEPT (8 filas) y 15.4 % en ACCEPT_FLAGGED (39 filas). Antes eran 0 % y 3.6 %.
- **AUTO_ACCEPT se sostiene**, pero con pocas filas: 23 en el periodo nuevo, 52 en total entre los dos periodos.
- **ACCEPT_FLAGGED empeoró con direcciones que no se vieron al ajustar.** El 3.6 % de octubre salía de direcciones de un periodo que se usó para ajustar las reglas; el 15.4 % es lo que se espera de direcciones nuevas. Sus errores son sobre todo de 50 a 150 m (el 94 % queda a 150 m o menos): la calle suele ser la correcta y falla la ubicación del número sobre ella.
- Entre los dos periodos hay unas 540 direcciones oro en Miraflores, suficientes para trabajar ACCEPT_FLAGGED sin sobreajustar a 300 filas.

### Miraflores con la verdad GPS dentro del snapshot

Hasta el 2026-12-12 el snapshot no usaba el GPS de entrega: solo tenía anclas de OSM y 16 pines de operador. `snapshotbuild -gps` suma ahora las direcciones oro de dev como direcciones verificadas y como anclas de su número (1,415 direcciones, 855 anclas). Medido en test, que sigue fuera del snapshot:

| Miraflores, test | Snapshot 2026-10-16 | Snapshot con GPS |
|---|---:|---:|
| Sin revisión (cobertura) | 70.1 % | 80.9 % |
| Error en AUTO_ACCEPT | 0.0 % (26) | 0.0 % (43) |
| Error en ACCEPT_FLAGGED | 7.3 % (110) | 3.5 % (114) |
| Error de todo lo que pasa sin revisión | 5.9 % | 2.5 % |

Son 194 direcciones test de los dos periodos. Solo con las del periodo nuevo (79), ACCEPT_FLAGGED baja del 15.4 % al 4.1 %.

El acierto de cada distrito sale en la tabla "Acierto por distrito" de `geoeval` y, con `-html`, en un mapa (ver `docs/runbook.md`). Con la partición test, solo Miraflores, Surco y Jesús María pasan de 30 filas sin revisión.

### Validación cruzada y correcciones (2026-12-12, tarde)

La partición test deja pocas filas por distrito. `cmd/accuracy` mide con validación cruzada en 5 pliegues: cada dirección se mide con un snapshot construido sin ella, así se usan las 2,004 direcciones oro. El admin muestra el resultado en la página **Acierto** (ver `docs/runbook.md`).

Revisión uno por uno de los 23 errores de Miraflores sin revisión. Lo que se corrigió:

- **Nombres de calle de OSM recortados (441 nombres en Lima).** Al normalizar un nombre sin número, el apellido final que coincide con un distrito del Perú se tomaba como ubicación: "Avenida General Córdova" quedaba como "GENERAL"; lo mismo con Salaverry, Grau, Gamarra o Sánchez Carrión. El snapshot ahora normaliza los nombres de vía sin buscar la ubicación (`StreetOnly`).
- **Interiores en inglés o con error de tipeo:** "Dept.", "Apt." y "doto" son departamento (léxico 0.5.0). Antes el número del departamento quedaba como número de puerta.
- **"Av. Malecón X" es el malecón**, otra vía que la Av. X (convención en `docs/convenciones-etiquetado.md`).
- **Vía y número repetidos con algo después** ("X 572 X 572 dpto 501") se limpian.
- **Anclas de OSM fuera de secuencia:** un número ubicado lejos de sus dos vecinos, que están cerca entre sí, se descarta (22 en Lima). Una de ellas desviaba la Av. Santa Cruz más de 900 m.

| Miraflores, validación cruzada (612) | Antes | Después |
|---|---:|---:|
| Pasa sin revisión | 77.9 % | 80.7 % |
| Acierto de lo que pasa sin revisión | 95.2 % | 97.0 % |
| AUTO_ACCEPT | 107 de 107 | 131 de 131 |
| Bien resuelto sin revisión | 74.2 % | 78.3 % |

Quedan 15 errores sin revisión. Doce son de 50 a 100 m: la interpolación cae apenas fuera del umbral en calles con pocas anclas. Eso se arregla con datos (más números de puerta), no con reglas. Se probó una regla para usar las anclas del otro lado de la calle cuando encierran el número más de cerca: mejora 2 casos de Miraflores y empeora el total, así que no se adoptó.

### Numeración municipal de Miraflores (ADR 0007)

El catastro de Miraflores publica 33,957 números de puerta en su GeoServer (también en GEOIDEP). `cmd/catastrofetch` los descarga y `snapshotbuild -catastro` los suma como anclas: entran 27,816 (puertas principales sin letra cuya vía se encuentra en el snapshot).

| Miraflores, validación cruzada (612) | Sin catastro | Con catastro |
|---|---:|---:|
| Bien resuelto sin revisión | 78.3 % | 87.7 % |
| Pasa sin revisión | 80.7 % | 87.9 % |
| Acierto de lo que pasa sin revisión | 97.0 % | 99.8 % |
| AUTO_ACCEPT | 131 de 131 | 437 de 437 |

Después se sumaron también las **vías del catastro**: las 67 que OSM no tiene con su nombre entran con su trazo oficial, y el nombre oficial de cada vía pasa a ser alias de su calle y deja de serlo de otra (OSM tenía "Enrique Palacios" como alias de Atahualpa, y 15 direcciones caían ahí).

| Miraflores, validación cruzada (612) | Con numeración | Con numeración y vías |
|---|---:|---:|
| Bien resuelto sin revisión | 87.7 % | 90.8 % |
| Pasa sin revisión | 87.9 % | 91.0 % |
| Acierto de lo que pasa sin revisión | 99.8 % | 99.8 % |

El único error sin revisión está en la calle correcta, en la puerta del catastro, y el GPS queda a 68 m: un edificio alto con ingreso por otro frente. Las 56 direcciones que van a revisión son calles ambiguas (23), calles que no se encuentran (12, casi todas nombres que el texto abrevia distinto: "Gnrl", "Cap.", "Cmdte") y números fuera del rango conocido de su calle (9).

### Benchmark de Miraflores (160 casos)

`testdata/benchmark/miraflores.json`: 20 direcciones publicadas y 140 variantes (tipeos, número adelante, ruido, abreviaturas) más 20 casos límite, con la acción esperada. `cmd/benchmark` escribe las respuestas en el formato `report` y las compara.

| | Primera corrida | Ahora |
|---|---:|---:|
| Aciertos (solo texto) | 82 de 160 (51 %) | 144 de 160 (90 %) |
| MATCH esperados que aciertan | 77 de 140 | 133 de 140 |
| MATCH equivocados | 6 | 4 (2 con el distrito como campo) |

Lo que se corrigió, medido también contra el GPS (Miraflores: 13 direcciones más sin revisión, ninguna perdida, ningún error nuevo): tipeos de una letra en el nombre de la vía, número antes de la vía, ruido al inicio, "Dos de Mayo" = "2 de Mayo", desempate por número entre calles de nombres distintos, distrito con un tipeo, dos distritos en el texto, rangos de puertas, "077O", otro país al final.

**Seguridad (después de la revisión del validador):** solo un MATCH lleva coordenada de entrega; cualquier otro estado lleva el punto en `approximate_location`. La confianza se separa en la de la calle y la del punto, calibrada contra el GPS. Un campo `scope` por solicitud deja fuera lo que no es del cliente (con `-scope 150122`: 146 de 160).

**Punto 2 de la revisión:** números negativos ("-1057", INVALID), dos números alternativos ("400 o 770", a revisión), número antes de "de" cuando no puede ser una fecha ("615 de la Reserva"), entradas sin letras (INVALID) y la regla Este/Oeste: si el texto no dice la dirección y la calle existe con las dos, se pregunta cuando el distrito sale del texto y se acepta con marca cuando el cliente lo manda en su campo. Los tiempos se miden por etapa dentro de la misma llamada. Benchmark: 148 de 160 solo texto, 150 con `scope` 150122 y ningún MATCH equivocado; contra el GPS no cambia nada (son casos raros).

Queda: las tres APPROXIMATE (cuadra, cruce, lugar conocido) y los tipeos de dos letras.

### Benchmark v2 y certificación por distrito

`cmd/benchgen` arma el benchmark v2 con direcciones reales de clientes (GPS de entrega oro) de 5 distritos: 494 referencias, 4,670 casos con variantes (tipeos, número adelante, ruido, abreviaturas, letras en el número). La mitad de las referencias queda en un **holdout** que no se mira caso por caso. `cmd/benchmark -build-without-refs` construye su snapshot sin las referencias. Vive en `data/private/benchmark_v2/`.

Sin certificación (MATCH correcto a 50 m o menos del GPS; MATCH equivocados entre paréntesis):

| Distrito | dev | holdout |
|---|---:|---:|
| Miraflores | 85 % (1) | 87 % (1) |
| Jesús María | 47 % (57) | 49 % (45) |
| Surquillo | 38 % (39) | 47 % (8) |
| Santiago de Surco | 29 % (81) | 21 % (72) |
| San Juan de Lurigancho | 3 % (73) | 7 % (29) |

El v1 (160 casos de Miraflores) daba 93.8 %: era optimista. Fuera de Miraflores, sin catastro, el servicio entregaba MATCH equivocados entre el 2 % y el 18 % de las veces. Por eso se aceptan sin revisión solo los distritos certificados (`data/config/certified_districts.json`, hoy Miraflores; ver `docs/runbook.md`): con la certificación, 1 MATCH equivocado en cada grupo.

También salieron del v2: un error de orden entre calles empatadas que hacía que la misma dirección diera respuestas distintas (35 casos en paralelo; ahora 0) y ", Lima" al final con el distrito en su campo, que mandaba a revisión direcciones correctas.

### Hacia un segundo distrito (2026-12-12)

- **Ningún vecino publica su numeración.** Surquillo, Jesús María, San Isidro, Surco, Lince, Barranco, Pueblo Libre, Magdalena del Mar y San Borja: revisados GEOIDEP, sus portales y sus servidores. Magdalena tiene un GeoServer, pero sin capas de catastro. Plantilla para pedirla por la Ley 27806: `docs/solicitud-numeracion-municipal.md`.
- **Anclas de GPS plata** (`snapshotbuild -gps-plata`, activo por defecto): las direcciones con entregas válidas que no llegan a oro entran como anclas de su número, nunca como verificadas ni en lugar de un ancla existente. Benchmark v2 sin certificación: Miraflores de 85 % a 91 % en dev y de 87 % a 89 % en holdout (el mismo error); Surquillo de 47 % a 68 % en holdout, Jesús María de 49 % a 75 %, Surco de 21 % a 46 %.
- **Fuera de Miraflores el error de lo que se aceptaría sigue entre 8 % y 28 %:** la calle es correcta y el número se interpola a 50-150 m por falta de anclas. Ningún otro distrito se puede certificar todavía.
- **Excepción a la certificación:** en distritos no certificados se acepta una puerta exacta donde ya se entregó (GPS oro) o que marcó un operador: fuera de Miraflores acertaron 33 de 33. Las puertas de GPS plata (96.8 %) no alcanzan.

### Capa de lotes de Santiago de Surco, en modo medición (2026-12-15)

Una capa pública de ArcGIS Online (`LotesSantiagoSurco`) tiene 12,755 lotes del oeste de Surco (Chacarilla, Las Gardenias, Higuereta, Pancho Fierro) con vía y número de puerta. **No es oficial:** es de una cuenta personal, no declara fuente ni licencia y cualquiera la puede editar. También trae datos tributarios del predio, que no se descargan.

`cmd/lotesfetch` guarda una copia con fecha en `data/lotes/150140/` (solo vía, número, urbanización, manzana-lote y geometría). Con `snapshotbuild -lotes` (o `benchmark -lotes`), cada lote entra como ancla de su número en la calle cercana del mismo nombre, en el punto medio del lado que da a esa calle. Un ancla de lote nunca reemplaza a otra con el mismo número, y el GPS oro la reemplaza a ella. La fuente pública es `CAPA_DE_LOTES`. Entran 11,366 lotes; 861 no encuentran su calle porque OSM no la tiene.

Benchmark v2 sin certificación, Surco:

| | Sin la capa | Con la capa |
|---|---:|---:|
| dev | 57 % (76 MATCH equivocados) | 64 % (68) |
| holdout | 46 % (86) | 49 % (77) |
| dev, dentro de la zona de la capa (204 casos) | 72 % (19) | 90 % (10) |
| holdout, dentro de la zona de la capa (179 casos) | 64 % (24) | 70 % (15) |

- Los otros cuatro distritos no cambian.
- Dentro de la zona, las puertas exactas de la capa aciertan en todos los casos (134 de 134 MATCH a 50 m o menos). Los MATCH equivocados que quedan vienen de 3 direcciones y ninguno es de la capa: un ancla de GPS plata a 84 m, un número repetido mal leído y una calle resuelta en otra a 1.2 km.
- En el holdout la mejora es menor porque 39 de sus 179 casos no llegan a MATCH (calle ambigua o sin verificar), y ahí las anclas no influyen.
- Fuera de la zona (55 % de los casos de Surco) nada cambia: 48 % en dev y 34 % en holdout.
- Usarla con clientes requiere decidir sobre la fuente. Por ahora el snapshot publicado no la incluye.

### Barranco y Cercado de Lima con datos del Instituto Catastral, en modo medición (2026-12-28)

El ArcGIS del Instituto Catastral de Lima (ICL) publica las puertas de Barranco y las direcciones del Cercado. No se encontraron términos de uso. `cmd/iclfetch` baja solo vía, número y geometría a `data/lotes/150104/` y `data/lotes/150101/`, y entran con `-lotes`. Las puertas de Barranco no dicen su calle: se asigna por cercanía y las de esquina quedan fuera (entran 1,658 de 3,194). En el Cercado entran 45,840 de 53,896 números.

Medido con `geoeval -split all -ubigeo`, en snapshots sin ningún GPS de entrega (todas las entregas son verdad independiente). "Sin revisión" es AUTO_ACCEPT y ACCEPT_FLAGGED:

| Distrito y verdad | Sin revisión, antes → con ICL | Error sin revisión | A 50 m o menos (todas) |
|---|---:|---:|---:|
| Barranco, oro (44) | 66 % → 86 % | 14 % → 8 % | 68 % → 84 % |
| Barranco, oro y plata (272) | 61 % → 78 % | 25 % → 22 % | 54 % → 66 % |
| Cercado, oro (30) | 37 % → 57 % | 9 % → 0 % | 43 % → 77 % |
| Cercado, oro y plata (624) | 42 % → 68 % | 38 % → 20 % | 36 % → 62 % |

- Las filas oro son pocas; con plata el error incluye el ruido del GPS.
- Ninguno de los dos distritos queda para certificar.
- El snapshot publicado no incluye esta fuente.

### Más puertas con el mismo GPS de entrega, en modo medición (2026-12-29)

De 72,858 entregas, las reglas del ADR 0005 dejan 2,063 direcciones oro y 19,902 plata; unas 23,000 direcciones se descartan, casi todas porque la entrega se marcó a más de 50 m de la llegada. `cmd/gpsdoors` midió qué se puede recuperar, comparando cada punto con la puerta oficial del mismo número donde hay catastro o capa de lotes (Miraflores, Surco oeste, Barranco y el Cercado):

| Puerta | Puertas | A 50 m o menos de la puerta oficial |
|---|---:|---:|
| Oro actual | 1,348 | 99.8 % (427) |
| Plata coherente con los números vecinos de su calle | 2,662 | 99.8 % (576) |
| Descartada, con entregas que coinciden en días distintos | 614 | 99.6 % (250) |
| Descartada, coherente con los números vecinos | 1,335 | 100 % (338) |
| Plata a 25 m o menos de su calle, sin vecinos que la confirmen | 4,726 | 95.7 % (599) |
| Descartada a 25 m o menos de su calle, sin confirmar | 2,917 | 85.8 % (459) |
| Plata a más de 25 m de su calle | 1,756 | 12.2 % (181) |

"Coherente" es caer a 40 m o menos de donde la ubican sus dos vecinos de la misma paridad, o del vecino de número más próximo. Las plata a más de 25 m de su calle entraban hasta hoy como anclas (el límite era 120 m) y casi todas están mal.

Con esto, `gpsimport` guarda las direcciones descartadas como `gps_entrega_candidata` o `gps_entrega_repetida`, y `snapshotbuild -gps-coherencia` (también en `accuracy` y `benchmark`) las suma como anclas solo si se confirman, marca las plata coherentes y deja fuera lo que cae lejos de su calle. La fuente pública es `GPS_ENTREGA_CONFIRMADO` y cuenta como puerta conocida fuera de los distritos certificados, igual que el GPS oro. Las puertas de GPS confiables pasan de 1,351 a 4,644.

Verdad nueva: `data/private/golden_gps_v4.csv` (los dos periodos, léxico 0.7.0). Validación cruzada, sin certificación:

| | Sin coherencia | Con coherencia |
|---|---:|---:|
| Total: acierto de lo que pasa sin revisión | 88.6 % | 89.4 % |
| Miraflores | 99.8 % | 99.8 % |
| San Borja | 72.9 % | 79.3 % |
| Pueblo Libre | 78.9 % | 84.2 % |
| Jesús María | 87.8 % | 89.4 % |
| Surquillo | 92.1 % | 93.2 % |
| Santiago de Surco | 80.9 % | 82.1 % |

Fuera de Miraflores, la puerta exacta de GPS confirmado acierta 70 de 70 y la de GPS oro, 35 de 35. La plata sin confirmar, 60 de 64.

Benchmark v2 con la certificación activa (MATCH correctos; ninguno equivocado fuera de Miraflores):

| Distrito, holdout | Sin coherencia | Con coherencia |
|---|---:|---:|
| Surquillo (517) | 28 | 94 |
| Jesús María (453) | 0 | 67 |
| Santiago de Surco (435) | 29 | 78 |
| San Juan de Lurigancho (414) | 0 | 0 |
| Miraflores (483) | 430 | 430 |

- El acierto global mejora poco porque el error que queda no es de puertas conocidas: fuera de Miraflores, la interpolación del modelo de cuadras acierta el 65 % (190 direcciones) y es la mayor fuente de error. Eso solo se arregla con más puertas.
- Lo que sí cambia es cuánto se acepta sin revisión fuera de Miraflores sin sumar errores.
- 10,654 direcciones con GPS no entran porque su calle no se encuentra en el snapshot, y 9,324 porque son de manzana y lote o no traen número. Son las dos reservas de datos que siguen.
- El snapshot publicado usa `-gps-coherencia` desde `2026-12-31T024752Z`.

### Rangos de numeración por cuadra del Instituto Catastral, en modo medición (2026-12-29)

La capa "Vias LM" del ICL trae, por tramo de calle, la cuadra y el primer y el último número de cada lado. Se buscaron también otras fuentes públicas (COFOPRI, ArcGIS Online, Overture, OpenAddresses, datos abiertos): ninguna da vía, número y punto para San Borja, San Isidro, Jesús María o Surquillo.

Medida contra las puertas de GPS confiables, descartando los rangos que no son de la cuadra que dice su tramo:

| Distrito | Puertas con rango | El rango las ubica a 50 m o menos |
|---|---:|---:|
| Lince (172 puertas) | 82 % | 97 % |
| San Martín de Porres (447) | 39 % | 94 % |
| Miraflores (1,544) | 65 % | 76 % |
| Callao (48) | 40 % | 74 % |
| Barranco (130) | 65 % | 67 % |
| Surquillo (282) | 11 % | 61 % |
| Santiago de Surco (726) | 19 % | 37 % |

San Borja, San Isidro, Jesús María, San Miguel, La Molina, el Cercado, Pueblo Libre, Magdalena, Ate y San Juan de Lurigancho casi no tienen rangos.

`iclfetch -rangos 150116,150135` guarda cada rango como dos puntos (el primer y el último número, a 10 m de cada esquina) en `data/rangos/<ubigeo>/`, y entran con `-lotes` como anclas de la fuente `RANGO_DE_CUADRA`, sin reemplazar a ninguna. Validación cruzada, con `-gps-coherencia`:

| | Sin rangos | Con rangos |
|---|---:|---:|
| Lince (78): bien resuelto sin revisión | 70.5 % | 78.2 % |
| Lince: acierto de lo que pasa sin revisión | 90.2 % | 96.8 % |
| Lince: AUTO_ACCEPT | 16 de 16 | 23 de 23 |
| San Martín de Porres (53) | 41.5 % y 81.5 % | sin cambio |

- En Lince quedan 2 errores entre 63 direcciones sin revisión, a 55 m y 62 m. Son pocas filas para certificar.
- En San Martín de Porres no cambia nada: de sus 12,109 tramos, 7,954 no tienen nombre de vía y la verdad oro del distrito es casi toda de manzana y lote.
- El snapshot publicado no incluye esta fuente.

### Entregas con el nombre de calle acortado (2026-12-29)

De las direcciones con GPS, 10,654 no entraban al snapshot porque su calle "no se encuentra". Casi todas son nombres acortados o con otra grafía ("Av. Larco" por "Avenida José Larco", "Lord Nelson" por "Almirante Lord Nelson"): el resolver los entiende, pero el cargador de GPS pedía el nombre igual. Con `-gps-coherencia`, el cargador acepta una calle de nombre parecido si la entrega cae a 25 m o menos de ella. Entran 6,243 direcciones más.

Contra las puertas oficiales, con la calle hallada por nombre parecido: oro 100 % (89), plata coherente 94 % (72; las 4 que fallan están a 51-66 m), plata sin confirmar 87 % (106). Por eso la plata sin confirmar de nombre parecido no entra ni sirve de apoyo a otras.

| Validación cruzada, sin certificación | Solo coherencia | Con nombres parecidos y rangos de Lince |
|---|---:|---:|
| Total: bien resuelto sin revisión | 65.3 % | 66.5 % |
| Total: acierto de lo que pasa sin revisión | 89.4 % | 89.8 % |
| Jesús María: bien resuelto y acierto | 77.7 % y 89.4 % | 80.0 % y 90.4 % |
| Surquillo | 75.9 % y 93.2 % | 79.6 % y 93.5 % |
| San Isidro | 72.5 % y 86.0 % | 76.5 % y 88.6 % |
| Lince | 70.5 % y 90.2 % | 82.1 % y 98.5 % |
| Miraflores | 93.6 % y 99.8 % | 93.6 % y 99.7 % |

- Benchmark v2, holdout, con la certificación: los MATCH correctos fuera de Miraflores pasan de 239 a 316 (Surquillo 133, Jesús María 86, Surco 97), ninguno equivocado.
- Las puertas de GPS confiables quedan en 5,629 (eran 1,351 con solo el oro).
- El error nuevo de Miraflores es una dirección oro cuyo GPS cae donde está otro número de la misma calle: un número mal leído en la verdad, que antes iba a revisión.
- Al tener anclas calles que no tenían, 7 direcciones que iban a revisión pasan con una interpolación ancha y fallan, y otras 7 dejan de fallar.
- Lo que sigue sin encontrarse, según la lista de `gpsdoors -sin-calle`, son 3,847 nombres con 5,533 entregas; 3,604 de esos nombres tienen una o dos entregas. Solo 58 tienen tres o más entregas sobre una misma calle, y varios son centros comerciales o calles renombradas: es una lista para revisar en el editor, no para cargar sola.

### Cola de puertas de GPS (2026-12-30)

Las puertas de GPS que la numeración de su calle no confirma pasan a una cola del admin (**Puertas de GPS**, migración 0008). El operador ve el punto sobre la calle con los números vecinos, abre Street View y responde con una tecla: sí, no o no se ve.

- `snapshotbuild -gps-coherencia -cola-puertas` escribe la cola. Con la verdad v4, el catastro de Miraflores y la partición test fuera: 7,928 puertas en 4,654 calles; 3,285 plata sin vecinos que la confirmen, 2,876 descartadas por las reglas de la verdad y 1,767 plata con la calle hallada por nombre parecido. Santiago de Surco tiene 1,048, San Borja 502 y La Molina 458.
- La decisión no crea un ancla: confirma o descarta la fila de GPS de esa puerta, si su punto está a 30 m o menos del que vio el operador. La fila sigue fuera en su partición o en su pliegue, así que la medición no ve su propia respuesta.
- Una puerta confirmada entra como `GPS_ENTREGA_CONFIRMADO` y sirve de apoyo para confirmar a sus vecinas; una rechazada no entra ni como plata.
- La cola está cargada en la base local. Ningún operador ha decidido nada todavía: falta medir cuánto tarda cada puerta y qué fracción se confirma antes de estimar el esfuerzo.
- El snapshot publicado no cambia mientras no haya decisiones.

### Direcciones de manzana y lote con los lotes de COFOPRI: piloto, sin integrar (2026-12-30)

La verdad v4 tiene 8,769 direcciones de manzana y lote (4,515 oro o plata). El GPS propio no sirve para ubicar a otras: de 3,474 con urbanización, solo 52 comparten manzana con otra, y las urbanizaciones se escriben de 6,179 formas distintas.

La capa pública de lotes de COFOPRI (`FORMALIZACION_PSAD56`, con manzana, lote y pueblo; sin datos de personas) se probó en tres distritos, comparando el centro del lote con el GPS oro o plata de la dirección:

| Distrito | Direcciones | COFOPRI tiene ese lote a 60 m del GPS | Ubicadas por el texto | A 50 m o menos | A 100 m o menos |
|---|---:|---:|---:|---:|---:|
| Villa El Salvador | 699 | 78 % | 257 (37 %) | 87 % (112) | 90 % |
| San Juan de Lurigancho | 1,050 | 55 % | 211 (20 %) | 83 % (135) | 86 % |
| San Martín de Porres | 767 | 21 % | 75 (10 %) | 30 % (44) | 41 % |

- El lote existe; lo difícil es saber de qué pueblo habla el texto: el mismo par de manzana y lote está en una mediana de 11 pueblos de San Juan de Lurigancho y de 126 de Villa El Salvador.
- En Villa El Salvador casi todo se ubica por sector y grupo ("Sector 2 Grupo 9"), que COFOPRI trae en el nombre del pueblo. En San Juan de Lurigancho, por el nombre principal del pueblo con tolerancia a una letra, y la etapa o el grupo para desempatar.
- En San Martín de Porres no sirve: la mayoría de sus lotes no trae manzana y los nombres se repiten.
- Ubicar por un par de manzana y lote único en el distrito, sin nombre de pueblo, acierta solo el 67 %: descartado.
- El acierto no alcanza para aceptar sin revisión. Parte del error es del GPS plata, pero no se pudo separar: hay muy pocas filas oro (39, 17 y 11).
- Las cifras de esta tabla son del piloto, con scripts temporales; la integración que sigue las mejora.

### Lotes de COFOPRI en el resolver, en modo medición (2026-12-30)

`cmd/cofoprifetch -ubigeo <código>` guarda en `data/cofopri/<ubigeo>/lotes.json` los pueblos y los lotes de un distrito (nombre del pueblo, manzana, lote y centro del lote; nada del predio ni de sus titulares). Con `snapshotbuild -pueblos` (o `accuracy -pueblos`) entran al snapshot, y el resolver ubica en el centro de su lote las direcciones de manzana y lote sin número de puerta cuando reconoce el pueblo en el texto:

- por el nombre principal del pueblo, escrito como un nombre (al inicio o tras "AA.HH.", "Asoc.", "Coop."…), con una letra de tolerancia, y sin que la etapa, el sector o el grupo del texto contradigan los del pueblo (`LOT_BY_SETTLEMENT`);
- por sector y grupo, en el pueblo que lleva el nombre del distrito y que nadie escribe (`LOT_BY_SECTOR_GROUP`).

La respuesta sale con fuente `LOTE_COFOPRI`, precisión `ADDRESS_POINT` y decisión `ACCEPT_FLAGGED`; fuera de los distritos certificados va a revisión, como todo lo no verificado. Si el mismo lote aparece a más de 150 m en dos pueblos que cumplen, no se ubica.

Contra el GPS oro y plata de las direcciones de manzana y lote sin número de puerta (`cmd/lotseval`, trece distritos descargados):

| Distrito | Direcciones | Ubicadas por lote | A 50 m o menos | A 100 m o menos | Solo oro, a 50 m |
|---|---:|---:|---:|---:|---:|
| Villa El Salvador | 220 | 105 (48 %) | 88 % | 91 % | 6 de 6 |
| San Juan de Lurigancho | 546 | 104 (19 %) | 89 % | 92 % | 4 de 5 |
| Callao (zona apagada en el servicio) | 309 | 46 (15 %) | 78 % | 83 % | 3 de 4 |
| San Juan de Miraflores | 183 | 40 (22 %) | 62 % | 82 % | 2 de 2 |
| Ate | 359 | 37 (10 %) | 81 % | 84 % | 3 de 3 |
| Puente Piedra | 203 | 24 (12 %) | 71 % | 88 % | — |
| Los Olivos | 270 | 19 (7 %) | 79 % | 84 % | 1 de 2 |
| Chorrillos | 222 | 10 (5 %) | 90 % | 90 % | — |
| Ventanilla (zona apagada) | 65 | 9 (14 %) | 78 % | 89 % | — |
| Carabayllo | 84 | 8 (10 %) | 75 % | 75 % | — |
| Santa Anita | 124 | 5 (4 %) | 80 % | 80 % | 1 de 1 |
| Lurigancho | 125 | 2 (2 %) | 100 % | 100 % | — |
| Comas | 16 | 1 (6 %) | 100 % | 100 % | — |
| **Total** | 2,726 | 410 (15 %) | 82 % | 88 % | 20 de 23 |

Por sector y grupo: 88 % a 50 m (102, todas en Villa El Salvador). Por el nombre del pueblo: 80 % (308).

- Antes, esas direcciones quedaban en el centro de la urbanización, en la calle o en el distrito, casi todas en revisión.
- Qué tan limpia es cada cifra: las reglas se ajustaron primero mirando los errores de San Juan de Lurigancho; con esas reglas, los nueve distritos de Lima nuevos dieron 70 % a 50 m (164 ubicadas). Mirando esos errores se apretó la tolerancia de escritura y se dejó de leer como pueblo el nombre de una vía con tipo ("Calle Los Pinos"). Callao y Ventanilla se midieron después de ese ajuste, sin mirar antes sus errores: 78 % a 50 m (55). Esa es la cifra más honesta para un distrito nuevo.
- Fuera de Villa El Salvador se ubica poco (2 % a 22 %): la mayoría de las direcciones nombra urbanizaciones que no están en COFOPRI o no deja reconocer el pueblo.
- Los errores que quedan (49 a más de 100 m, la mitad a más de 1 km) son sobre todo pueblos homónimos: el texto dice "Santa Rosa" y COFOPRI tiene otro Santa Rosa en el distrito. Dos reglas probadas y descartadas porque quitaban más aciertos que errores: exigir que el lote quede a 2 km o menos de la urbanización del mapa, y no cruzar "Urb." con asentamientos.
- En la validación cruzada (solo filas oro) el total no se mueve: 66.2 % a 66.6 % bien sin revisión.
- En COFOPRI muchos lotes vienen sin pueblo, manzana o lote (en Ate, 45 mil de 70 mil) y no se usan. No se investigó la causa: el servicio bloqueó la consulta que los contaba.
- San Martín de Porres no se descargó: en el piloto no sirvió.
- Desde el snapshot `2026-12-30T204156Z` el archivo publicado lleva los lotes de Villa El Salvador (`-pueblos data/cofopri/150142`), y solo esos. Contra el anterior (`2026-12-12T211327Z`), en la partición test del GPS oro: AUTO_ACCEPT igual (210 filas, 98.1 % a 50 m), Miraflores igual, y cuatro direcciones de Villa El Salvador pasan a ubicarse por sector y grupo. Villa El Salvador no es un distrito certificado: en el servicio esas direcciones siguen en revisión, pero con el punto del lote. La capa no declara licencia.

### Manzana y lote: más pueblos reconocidos en el texto (2026-12-31)

De las 2,726 direcciones de manzana y lote de los trece distritos con capa de COFOPRI, antes de este cambio:

| Qué pasa con la dirección | Direcciones |
|---|---:|
| Ubicada por su lote | 412 |
| COFOPRI tiene ese lote a 60 m del GPS, pero el texto no deja reconocer el pueblo | 726 |
| COFOPRI tiene otros lotes a 60 m, no ese | 438 |
| COFOPRI no tiene lotes a 60 m | 1,150 |

Lo que se cambió, todo sobre el segundo grupo:

- **Otros nombres del pueblo** (`lots.Alt`, campo `Alt` del snapshot): el pueblo dentro de un plan integral, el nombre entre paréntesis y el sector con nombre propio.
- **Nombre principal más limpio:** fuera las siglas con puntos, "ex fundo", "popular", "propietarios"; "muni" es "municipal"; "primero de…" y "1ro de…" son el mismo nombre.
- **Sector y grupo abreviados o pegados:** "ST3 GP13", "SCT 3 GR 13", "SECTOR3GRUPO13"; grupos con letra ("5A").
- **La subdivisión antes del nombre:** "Sector IV Los Olmos".
- **Desempate entre etapas del mismo pueblo:** cuenta solo la subdivisión que el pueblo tiene (una etapa que el pueblo no lleva ya no lo descarta); si el texto no dice nada, decide la letra de la manzana cuando el pueblo se divide en grupos con letra ("L12" está en el grupo L). Sale con el flag `LOT_BY_BLOCK_GROUP`.

| | Antes | Ahora |
|---|---:|---:|
| Ubicadas por lote (de 2,726) | 412 (15 %) | 525 (19 %) |
| A 50 m o menos | 82 % | 82 % |
| A 100 m o menos | 88 % | 88 % |
| Solo oro, a 50 m | 20 de 23 | 23 de 26 |
| Villa El Salvador, ubicadas | 105 (48 %) | 127 (58 %) |
| San Juan de Lurigancho, ubicadas | 105 (19 %) | 148 (27 %) |
| San Juan de Miraflores, ubicadas | 40 (22 %) | 60 (33 %) |
| Callao, ubicadas | 46 (15 %) | 60 (19 %) |

Por cómo se reconoció: sector y grupo 88 % a 50 m (121), nombre del pueblo 80 % (386), letra de la manzana 89 % (18).

- **Probado y descartado:** aceptar el nombre del pueblo en cualquier lugar del texto (58 % a 50 m, 38 direcciones) y aceptar solo una parte del nombre (52 %, 214; 50 % aun limitado al inicio del nombre). Ubican muchas más, pero el texto suele nombrar otra urbanización que comparte palabras con un pueblo de COFOPRI.
- **Sesgo de la medición:** las reglas se ajustaron mirando estas mismas direcciones; no hay un distrito apartado esta vez.
- **Lo que no sale del texto:** 1,150 direcciones están donde COFOPRI no tiene lotes (urbanizaciones formales). Las capas "Lotes LM" y "Manzana LM" del Instituto Catastral no sirven para esto: no traen letra de manzana ni número de lote.
- **Para que rija** hay que desplegar el binario del resolver junto con un snapshot reconstruido (los otros nombres van en el archivo).
- **Publicado** en el snapshot `2026-12-31T060229Z`, con los mismos datos que el anterior (`2026-12-31T024752Z`). En la partición test del GPS oro las cifras son idénticas (AUTO_ACCEPT 242, Miraflores 95.9 % y 100 %). En Villa El Salvador, contra oro y plata, las ubicadas por lote pasan de 109 a 125 de 220, con 87 % y 86 % a 50 m; las seis ubicadas por nombre de pueblo aciertan tres.

### Manzana y lote: el lote junto a la calle de la dirección (2026-12-31)

Muchas direcciones de manzana y lote no nombran el pueblo, pero sí una calle. Cuando ningún pueblo sale del texto, el resolver busca esa calle y se queda con los lotes de esa manzana y ese número que estén a 60 m o menos de ella (`LOT_BY_STREET`). Condiciones: el nombre lleva a una sola calle del distrito, admite a lo más un error de escritura y la distingue ("Calle 4" y "Avenida Principal" no cuentan).

Contra el GPS oro y plata, trece distritos (`cmd/lotseval -callao`):

| | Antes | Ahora |
|---|---:|---:|
| Ubicadas por lote (de 2,726) | 525 (19 %) | 628 (23 %) |
| A 50 m o menos | 82 % | 82 % |
| A 100 m o menos | 88 % | 88 % |
| Solo oro, a 50 m | 23 de 26 | 30 de 33 |
| San Juan de Lurigancho, ubicadas | 148 (27 %) | 175 (32 %), 87 % a 50 m |
| Callao, ubicadas | 60 (19 %) | 74 (24 %), 81 % |
| San Juan de Miraflores, ubicadas | 60 (33 %) | 71 (39 %), 69 % |

Por la calle: 103 direcciones, 82 % a 50 m y 87 % a 100 m.

- **Variantes medidas y descartadas:** aceptar calles homónimas (varias con el mismo nombre en el distrito) o de nombre genérico ubica 259, pero con 73 % a 50 m; en San Juan de Lurigancho solo, esa variante daba 88 %, y por eso no se generalizó. Exigir además que el texto no traiga urbanización deja 32 con 94 %: muy pocas.
- **Sesgo:** la regla se pensó mirando San Juan de Lurigancho y sus condiciones se eligieron con los trece distritos a la vista.
- `lotseval` ahora desglosa las no ubicadas según lo que la capa tiene a 60 m del GPS (ese lote, otros lotes o nada) y, con `-sin-ubicar`, lista en un archivo privado las que sí tienen su lote en la capa. Tras este cambio quedan 536 con su lote en la capa y sin reconocer, 419 con otros lotes y 1,143 sin lotes.
- **Publicado** en el snapshot `2026-12-31T063316Z`: lleva los lotes de Villa El Salvador y, desde esta versión, los de San Juan de Lurigancho. Contra el anterior (`2026-12-31T060229Z`), en la partición test del GPS oro: AUTO_ACCEPT igual (242), Miraflores igual (95.9 % sin revisión, 100 % de acierto), Lince igual; San Juan de Lurigancho (34 filas) pasa de 32.4 % a 38.2 % sin revisión y de 45.5 % a 53.8 % de acierto. Contra oro y plata, 169 de sus 545 direcciones de manzana y lote se ubican por lote, 87 % a 50 m. No es un distrito certificado: en el servicio siguen en revisión, con el punto del lote.

### Manzana y lote: par único en el distrito con respaldo del texto (2026-12-31)

Mirando el Callao salieron dos reglas más, que solo entran cuando ni el nombre del pueblo ni la calle ubican la dirección. Las dos piden que el par de manzana y lote exista en un solo lugar del distrito y algo más en el texto:

- `LOT_BY_UNIQUE_BLOCK`: la manzana tiene código propio (letra y número, o dos o tres cifras) y el sector o el grupo del texto es el del pueblo de ese lote.
- `LOT_BY_PARTIAL_NAME`: el texto trae, escrita como un nombre, una parte del nombre del pueblo de ese lote.

Contra el GPS oro y plata, trece distritos (`cmd/lotseval -callao`):

| | Antes | Ahora |
|---|---:|---:|
| Ubicadas por lote (de 2,726) | 628 (23 %) | 657 (24 %) |
| A 50 m o menos | 82 % | 82 % |
| A 100 m o menos | 88 % | 88 % |
| Callao, ubicadas | 74 (24 %), 81 % a 50 m | 85 (28 %), 84 % |

Por la manzana única: 13 direcciones, 92 % a 50 m. Por el nombre parcial: 16, 88 %.

- **Sin el respaldo no sirven:** la manzana de código propio y única en el distrito, sola, ubica 209 con 46 % a 50 m (69 % si el código es numérico). En el Callao sola sí acertaba (81 %), pero no se generaliza: el lote suele estar donde la capa no llega.
- **Lo que queda en el Callao:** 56 direcciones con su lote en la capa y sin reconocer (nombres de pueblo dichos a medias sobre pares que se repiten), 47 con otros lotes y 120 sin lotes. De sus errores a más de 100 m, la mitad son una urbanización formal que se llama igual que un asentamiento de la capa; la regla que los separaba ya se midió y se descartó.
- El Callao sigue apagado en el servicio (`data/config/zones.json`), así que sus lotes no se publican: no cambiarían ninguna respuesta.

### Manzana y lote: nombres con números y fechas (2026-12-31)

Mirando San Juan de Miraflores, donde muchos pueblos y sectores llevan una fecha por nombre:

- "Seis de Julio" y "6 de Julio", "Los Olmos II" y "Los Olmos 2" son el mismo nombre.
- "Sector 12 de Noviembre" es un sector con nombre propio, no el sector 12: entra como otro nombre del pueblo y deja de leerse como subdivisión.
- "Pobladores" ya no cuenta como parte del nombre.
- En la regla del par único en el distrito (`LOT_BY_PARTIAL_NAME`) también vale el nombre completo del pueblo en cualquier lugar del texto ("Sector Los Olmos Monteverde Alto").

| | Antes | Ahora |
|---|---:|---:|
| Ubicadas por lote (de 2,726, trece distritos) | 657 (24 %) | 673 (25 %) |
| A 50 m o menos | 82 % | 82 % |
| A 100 m o menos | 88 % | 88 % |
| San Juan de Miraflores, ubicadas (de 184) | 73 (40 %), 67 % a 50 m | 82 (45 %), 70 % |

- **San Juan de Miraflores acierta menos a 50 m que los demás** (70 %, contra 82 % del total), pero a 100 m da 85 %. No es un desfase de la capa: la mediana de la diferencia entre el lote y el GPS es de 7 m al este y 8 m al norte, como en los otros distritos. Es más dispersión (el cuartil alto de la distancia es 49 m; en San Juan de Lurigancho y Villa El Salvador, 27 y 28 m).
- **Lo que queda ahí:** el pueblo más grande del distrito viene en la capa como uno solo, y las direcciones nombran sectores suyos que la capa no separa; tres errores de más de 2 km son de un mismo asentamiento.
- San Juan de Miraflores no se publicó: sigue en modo medición.
- **Snapshot publicado `2026-12-31T143347Z`**, con los mismos datos que el anterior (`2026-12-31T063316Z`; lotes de Villa El Salvador y San Juan de Lurigancho): este cambio modifica cómo se guardan los nombres de los pueblos, y el binario nuevo necesita un archivo construido con él. En la partición test del GPS oro, igual que el anterior con su binario: AUTO_ACCEPT 242, Miraflores 95.9 % sin revisión y 100 % de acierto, Lince igual. Contra oro y plata, en los dos distritos con lotes: 301 de 765 ubicadas por lote, 86 % a 50 m.

### Ate: por qué COFOPRI ubica poco, y el catastro urbano de COFOPRI (2026-12-31)

**Lotes sin la letra de la manzana.** En la capa de formalización muchos lotes traen su pueblo y su número, pero no la letra de la manzana; sí traen el id de la manzana, y la letra está en la capa de manzanas del mismo servicio. `cofoprifetch` ahora la cruza. En Ate los lotes útiles pasan de 25,250 a 40,696 (15,446 completados). En los otros doce distritos el cruce casi no aporta (de 0 a 129 lotes).

**Aun así Ate no se mueve:** 45 → 47 ubicadas de 359. Los lotes recuperados no están donde caen las entregas. De las 335 direcciones de manzana y lote de Ate con GPS oro o plata:

| Qué tiene COFOPRI a 60 m del GPS | Direcciones |
|---|---:|
| Lotes con pueblo, manzana y número | 107 |
| Solo lotes dibujados, sin ningún dato | 190 |
| Nada | 38 |

Los lotes sin datos (unos 27 mil en Ate) tampoco tienen datos en la capa de manzanas. Con esta fuente Ate no da más.

**Catastro urbano de COFOPRI** (servicio `Catastro_PCDPI`, capas Lotes y Habilitaciones): lotes con la manzana y el lote que les da la municipalidad y el nombre de su habilitación urbana. `cofoprifetch -catastro -ubigeo <código>` lo guarda en `data/cofopri/<ubigeo>-catastro/lotes.json` con el mismo formato, así que entra por `-pueblos` sin cambios en el resolver. Solo se guardan el nombre de la habilitación, la manzana, el lote y el centro del lote.

- **Cobertura en Lima:** con manzana municipal, Lurigancho 39,560 lotes, San Martín de Porres 16,532, Punta Hermosa 2,988, Puente Piedra 2,652, San Juan de Lurigancho 1,746, Chorrillos 730. En Ate hay 81,514 lotes y ninguno trae manzana.
- **Lurigancho** (125 direcciones): con la formalización sola, 7 ubicadas; sumando el catastro, 30 (24 %), 93 % a 50 m y 100 % a 100 m.
- **San Martín de Porres** (413 direcciones): ninguna ubicada. El catastro cubre el sur del distrito y las direcciones de manzana y lote están al norte.
- **Puente Piedra y Chorrillos** (medidos el 2026-12-31, sumando el catastro a la formalización): no aportan. Puente Piedra trae 6 habilitaciones y 2,632 lotes, y pasa de 34 a 35 ubicadas de 203; Chorrillos trae una sola habilitación con 723 lotes y se queda en 26 de 222. En los dos, la mayoría de las direcciones sin ubicar sigue donde ninguna de las dos capas tiene lotes (106 y 146).
- **Punta Hermosa** (medido el 2026-12-31): el catastro no se puede usar. Sus 3,018 lotes traen el código de su habilitación, pero la capa de habilitaciones no tiene ninguna de ese distrito, así que no hay nombre con que cruzar el texto. El distrito además pesa poco: 8 direcciones de manzana y lote con GPS oro o plata. Con la formalización (9 pueblos, 2,268 lotes) se ubican 3, las tres por la calle, 2 a 50 m y las 3 a 100 m.
- **San Juan de Lurigancho** (medido el 2026-12-31): no aporta nada. El catastro trae 13 habilitaciones y 1,653 lotes, todos en el borde norte del distrito (la zona de Jicamarca), y con él se ubican las mismas 182 direcciones de 545 que con la formalización sola; tampoco cambia lo que queda sin ubicar.
- Con esto el catastro urbano quedó medido en todos los distritos de Lima donde trae manzana municipal: solo sirve en Lurigancho.
- Para leer sus nombres, el número de etapa dejó de ser parte del nombre del pueblo ("Los Olmos II Etapa" es Los Olmos, etapa 2).

Trece distritos más el catastro de Lurigancho (`cmd/lotseval -callao`): 698 ubicadas de 2,726 (26 %), 82 % a 50 m y 88 % a 100 m. Sin el catastro, 675.

**Publicado** en el snapshot `2026-12-31T151628Z`: a los lotes de Villa El Salvador y San Juan de Lurigancho (vueltos a descargar el 2026-12-31) se suman los de Lurigancho, formalización y catastro urbano. Contra el anterior (`2026-12-31T143347Z`), en la partición test del GPS oro: AUTO_ACCEPT igual (242), Miraflores igual (95.9 % sin revisión, 100 % de acierto), Lince y San Juan de Lurigancho iguales. Contra oro y plata, en los tres distritos con lotes: 332 de 890 direcciones de manzana y lote ubicadas por lote, 87 % a 50 m (antes 301 de 765). Lurigancho no es un distrito certificado: en el servicio sigue en revisión, con el punto del lote. El catastro urbano tampoco declara licencia.

### Calles de COFOPRI para las direcciones sin calle: medido y descartado (2026-12-31)

Los dos servicios de COFOPRI traen vías con nombre: la capa "Calles" de la formalización (por pueblo; 10,797 tramos en San Juan de Lurigancho, 5,507 en Ate) y los ejes de vía del catastro urbano (4,883 en Ate, 3,385 en Lurigancho). Se probaron en Ate, San Juan de Lurigancho y Lurigancho, sumadas al snapshot como las vías del Instituto Catastral (`-vias`) y dejando fuera los nombres genéricos ("Pasaje 2", "Calle S/N"), que son tres de cada cuatro tramos.

Contra el GPS oro y plata de las direcciones con calle en el texto (19,712; 1,576 sin encontrar la calle):

| | Resultado |
|---|---:|
| Direcciones que pasan a encontrar calle | 112 |
| De esas, con el GPS a 40 m o menos de la calle hallada | 32 |
| Direcciones que cambian de calle | 125 |
| De esas, pasan de una calle a 40 m del GPS a una más lejos | 53 |
| De esas, pasan de una calle lejos a una a 40 m | 3 |

Hace más daño que bien. Las causas, vistas en los casos:

- **Tramos cortos de calles que OSM ya tiene con otra grafía.** COFOPRI dibuja solo el pedazo que cruza su pueblo; entra como calle nueva con el nombre exacto y le gana a la de OSM, que es la misma y está completa.
- **Nombres truncados** ("Miguel", "Manuel", el final cortado de una avenida larga), que coinciden en parte con muchas direcciones.
- **Ejes del catastro urbano mal ubicados:** varios quedan a 7 y hasta 20 km de las entregas que los nombran, y el tipo de vía viene con prefijos que no se leen.
- Sumar solo los nombres que no existen en el distrito con ningún tipo de vía no lo arregla (36 empeoran de 101 que cambian), y dejar de quitarle alias a las calles de OSM tampoco.

El código de la prueba no se dejó en el repositorio. Si se retoma, lo aprovechable sería usar el nombre de COFOPRI como alias de la calle de OSM que pasa por el mismo sitio con una letra de diferencia, no como calle nueva; esas direcciones ya encuentran su calle hoy, con menos puntaje.

### Manzana y lote en doce distritos que las reglas no vieron (2026-12-31)

Se bajaron los lotes de COFOPRI de los distritos que faltaban con más direcciones de manzana y lote y se midieron tal cual, sin mirar antes sus errores ni ajustar nada con ellos (salvo San Martín de Porres, de donde salió un arreglo: "Pro" es parte del nombre de un pueblo, menos en "pro vivienda"). Es la cifra más limpia que hay para un distrito nuevo:

| Distrito | Direcciones | Ubicadas por lote | A 50 m o menos | A 100 m o menos |
|---|---:|---:|---:|---:|
| San Martín de Porres (con su catastro urbano) | 413 | 34 (8 %) | 71 % | 82 % |
| Santiago de Surco | 94 | 19 (20 %) | 74 % | 89 % |
| Villa María del Triunfo | 49 | 18 (37 %) | 78 % | 89 % |
| Rímac | 43 | 17 (40 %) | 65 % | 76 % |
| El Agustino | 45 | 14 (31 %) | 79 % | 93 % |
| Independencia | 21 | 10 (48 %) | 70 % | 90 % |
| Lurín | 40 | 10 (25 %) | 60 % | 80 % |
| La Molina | 55 | 5 (9 %) | 80 % | 100 % |
| Chaclacayo | 30 | 4 (13 %) | 50 % | 100 % |
| Punta Hermosa | 8 | 3 (38 %) | 67 % | 100 % |
| Bellavista (zona apagada) | 24 | 2 (8 %) | 100 % | 100 % |
| Pachacámac | 18 | 0 | — | — |
| **Total** | 840 | 136 (16 %) | 71 % | 87 % |

Por el nombre del pueblo: 66 % a 50 m (65). Por la calle: 74 % (65). Por nombre parcial sobre un par único: 6 de 6.

- **Lectura:** en distritos nuevos la ruta de lotes acierta 71 % a 50 m, no el 82 % de los trece distritos con que se ajustaron las reglas; a 100 m la diferencia casi desaparece (87 % y 88 %). Ese 82 % está inflado por el ajuste.
- **San Martín de Porres**, el distrito con más direcciones de manzana y lote sin capa, sigue sin salida: 266 de 413 caen donde COFOPRI no tiene lotes.
- **Probado y descartado contra los homónimos:** no ubicar por el nombre del pueblo cuando el lote queda a más de 300 m de la calle que escribe la dirección (si esa calle es única y de nombre distintivo). En los trece distritos de referencia quita 20 direcciones, más o menos tantas correctas como equivocadas (82 % → 83 % a 50 m), y en los doce nuevos quita una. Con 600 y 1,200 m, lo mismo.
- Ninguno de estos distritos se publicó. Los trece de referencia, más el catastro de Lurigancho, quedan en 697 ubicadas de 2,726 con 82 % a 50 m tras el arreglo de "Pro" (antes 698).
- El snapshot publicado no cambia: reconstruido con este código da las mismas cifras que `2026-12-31T151628Z`.

### Verdad v5: entregas hasta el 2026-12-31 (2026-12-31)

Se exportaron las entregas del 2026-12-12 al 2026-12-31 para juntar más filas oro de Lince. No las hay: de 3,812 entregas nuevas, 3,321 son de Miraflores y una de Lince. Desde diciembre la operación con GPS es casi solo Miraflores.

Verdad nueva y vigente: `data/private/golden_gps_v5.csv` (76,670 entregas, generada con el normalizador actual). Contra la v4:

| | v4 | v5 |
|---|---:|---:|
| Filas oro | 2,063 | 2,226 |
| Filas oro de Miraflores | 612 | 729 |
| Filas oro de Lince | 78 | 80 |

Validación cruzada, sin certificación:

| | Filas | Bien sin revisión | Acierto sin revisión | Acierto AUTO_ACCEPT |
|---|---:|---:|---:|---:|
| Total, v4 | 2,019 | 68.4 % | 90.3 % | 98.1 % (799) |
| Total, v5 | 2,180 | 69.4 % | 90.8 % | 98.7 % (873) |
| Miraflores, v4 | 612 | 94.8 % | 99.8 % | 99.8 % (501) |
| Miraflores, v5 | 729 | 94.7 % | 99.9 % | 99.8 % (595) |
| Lince, v4 | 78 | 76.9 % | 92.3 % | 100 % (22) |
| Lince, v5 | 80 | 75.0 % | 90.9 % | 100 % (18) |

**Publicado** el snapshot `2026-12-31T161008Z`, construido con la v5 (mismas capas que el anterior). Comparado con el anterior (`2026-12-31T151628Z`) sobre la partición test de la v5:

- Al regenerar la verdad con el normalizador actual, algunas direcciones cambiaron de partición: 12 filas oro que hoy son de prueba estaban dentro del snapshot anterior. Con ellas el anterior parece mejor (AUTO_ACCEPT 293 contra 271); es una fuga, no una pérdida.
- Sin las filas que el anterior ya conocía: aceptadas sin revisión 486 y 485 de las mismas filas, AUTO_ACCEPT 271 → 264 con el acierto a 50 m de 98.5 % → 98.9 %, Miraflores igual (223 filas, 96.4 % sin revisión, 100 % de acierto), Lince igual (84.6 % sin revisión).
- La ruta de lotes no cambia: 332 de 892, 87 % a 50 m.

**Lince:** certificarlo juntando más oro no es viable mientras no haya entregas ahí. Queda con 80 filas.

### Lectura del texto tras el número (2026-12-28, léxico 0.7.0)

"Entre …" después de un número es referencia, "dto" es departamento y "Gnrl", "Cmdte" y "Alm" se expanden. Antes, "900, entre la cuadra 2" tomaba el 2 como número de puerta. Validación cruzada: Miraflores pasa de 92.5 % a 93.3 % bien sin revisión (5 direcciones que iban a revisión), con 99.8 % de acierto; ninguna dirección empeora. "Lizardo Montero" (en el catastro, "Contralmirante Montero") sigue sin encontrarse: es un alias para cargar en el editor.

### Toda Lima (referencia para los distritos siguientes)

`go run ./cmd/geoeval -golden data/private/golden_gps_v3_nuevo.csv -quality oro -split test` (509 filas, la partición test nunca se usó como ancla):

| Se acepta sin revisión | Cobertura | Error según umbral |
|---|---:|---:|
| Solo AUTO_ACCEPT | 6.5 % | 6.1 % |
| AUTO_ACCEPT y ACCEPT_FLAGGED | 45.6 % | 22.0 % |

Con `-split all` (1,660 filas) da casi lo mismo: 6.5 % y 22.1 %.

- **Mezcla de distritos.** En julio-octubre el 68 % de las entregas iba a Miraflores; en el periodo nuevo es el 16 % y el resto se reparte por toda Lima.
- **La verdad no cambió; cambió la muestra.** Las 10 direcciones oro que están en los dos periodos caen a 8 m de mediana entre una medición y otra. La separación entre la llegada y la entrega en la app es igual o menor que antes (mediana de 14 a 27 m por mes).
- **Tampoco depende del cliente.** Las dos cuentas con más entregas ya estaban en la medición anterior y hoy dan 22 % y 21 % hasta ACCEPT_FLAGGED.
- **Por distrito** (hasta ACCEPT_FLAGGED): Miraflores 14 %, San Isidro 8 %, Surquillo 10 %, Santiago de Surco 26 %, Jesús María 20 %, San Juan de Lurigancho 61 %, San Borja 40 %, Comas 36 %. Fuera de Miraflores, AUTO_ACCEPT falla en 7 de 85 direcciones (8.2 %).
- **Los errores son sobre todo de 50 a 150 m.** En ACCEPT_FLAGGED, el 91 % queda a 150 m o menos, pero solo el 66 % a 50 m. El problema está más en la ubicación sobre la calle (interpolación, cuadras, anclas) que en elegir la calle equivocada.
- **El score sigue sin ser una probabilidad:** con score 1.00 acierta el 67 %.
- **Ningún flag explica el error por sí solo:** todos los frecuentes fallan entre el 20 % y el 31 %.

### Medición anterior (2026-10-24, 299 de 301 direcciones en Miraflores)

`go run ./cmd/geoeval -golden data/private/golden_gps_v2.csv -quality oro -split all` (snapshot del 2026-10-16, 301 direcciones oro):

| Se acepta sin revisión | Cobertura | Error según umbral |
|---|---:|---:|
| Solo AUTO_ACCEPT | 9.6 % | 0.0 % |
| AUTO_ACCEPT y ACCEPT_FLAGGED | 67.8 % | 4.9 % |

- En la partición test (97 filas, nunca usadas como anclas) los números se sostienen: 0 % en AUTO_ACCEPT y 3.6 % en ACCEPT_FLAGGED.
- La verdad plata (1,844 filas) da errores mucho mayores en ACCEPT_FLAGGED (28.5 % en test). Sirve para encontrar casos, no para medir. Se suponía que buena parte de ese error venía del GPS; la medición del 2026-12-12, con un 22-25 % en oro, indica que era sobre todo del resolver.
- **El score no es una probabilidad.** Con score 1.00 acierta el 88 %; con 0.80-0.90, el 82 %. La decisión discrimina mejor que el score. Para calibrarlo hace falta más verdad oro.
- Ningún flag de ACCEPT_FLAGGED concentra el error: el peor (`ABBREVIATION_EXPANDED`) falla en el 9.8 % de 41 filas. Endurecer reglas con 301 filas sería sobreajuste.

## Pendientes y bloqueos

El primero es de código; los demás no dependen del código.

1. **Lo que va a revisión en Miraflores** (9 % de las direcciones): calles ambiguas, títulos abreviados ("Gnrl", "Cap.", "Cmdte") y números fuera del rango conocido. Confirmar por escrito con la municipalidad el uso de su numeración con clientes (ADR 0007). Antes de abrir el siguiente distrito, ver si su municipalidad publica la numeración y medir en la página Acierto. Fuera de Miraflores, AUTO_ACCEPT falla en el 8 %: hay que resolverlo antes de abrir el siguiente distrito.
   - **Pendiente para después (2026-12-15), trabajo independiente:**
     - Miraflores: títulos abreviados ("Gnrl", "Cap.", "Cmdte"; 12 direcciones) y números fuera del rango conocido (9). Las calles ambiguas (23) se quedan en revisión.
     - Surco: decidir si la capa de lotes no oficial se usa con clientes (hoy solo en modo medición). Revisar los 3 MATCH equivocados de su zona: un ancla plata a 84 m, un número repetido mal leído y una calle resuelta a 1.2 km.
     - Otras fuentes: el catastro de Barranco de 2020 (descarga de 6.3 MB) y Geo Llaqta de COFOPRI para Surquillo.
2. **Decisiones de la Fase 0:**
   - el error máximo aceptado por nivel de precisión: con él se decide qué decisiones pasan sin revisión una vez corregido el error del punto 1;
   - quién opera la cola y con qué capacidad;
   - la nube y la región;
   - la comparación contra geocoders comerciales (requiere cuentas y presupuesto);
   - la confirmación del uso de ChatGPT con las direcciones de la muestra.
3. **Verdad oro:** con 2,048 direcciones ya se puede medir por distrito y calibrar el score. Conviene sacar un periodo nuevo cada mes o dos con `private/gps_entregas.sql`.
4. **Revisión humana del etiquetado:** las 16 dudas en `data/private/dudas_etiquetado_v1.xlsx`.
5. **Segunda muestra real**, de otro periodo, para medir el parseo sin el sobreajuste de la primera.
6. **Mapa base con licencia para producción:** el admin usa teselas de OSM, que solo sirven para desarrollo.

## Riesgos abiertos

- La cobertura de AUTO_ACCEPT es baja: 9.2 % en Miraflores. Que ACCEPT_FLAGGED pase sin revisión no está en discusión mientras falle en el 15 %.
- Al abrir otros distritos, AUTO_ACCEPT no se sostiene igual que en Miraflores (falla en el 8 % fuera de él). Cada distrito nuevo necesita su propia medición antes de activarse.
- En la periferia, OSM tiene pocas calles y pocas anclas. Ahí habrá más revisión hasta que el admin complete los datos.
- El admin enlaza a Google Maps y Street View para mirar; sus términos no permiten copiar coordenadas. La guía de operadores lo prohíbe, pero no hay control técnico.

### Alias por GPS y número de puerta (2026-12-30)

`cmd/gpsalias` busca otros nombres de calle en el GPS de entrega: toma las direcciones oro y plata cuya calle el resolver no encuentra y mira sobre qué calle del snapshot cayó la entrega (a 25 m o menos, y sin otra calle a 40 m).

La reserva de alias casi no existe. De 20,524 direcciones con calle, 1,780 no la encontraban (8.7 %), en 1,636 nombres distintos: casi ningún nombre se repite. Solo 2 nombres tienen dos direcciones sobre una calle de nombre parecido, y 7 más sobre una de otro nombre, que son sobre todo esquinas y calles vecinas. No hay nada que cargar en bloque; la lista (`-out`, privada) sirve para revisar en el editor.

Lo que sí salió de esa lista es un defecto del normalizador: en un tercio de esas direcciones el número de puerta quedaba dentro del nombre de la calle.

- Con más números después de la puerta ("… 155, frente al gimnasio 21"), se tomaba el último como puerta. Ahora la puerta es el primer número de dos cifras o más que sigue a un nombre sin dígitos; no cambia "Calle 5 245", "28 de Julio 500" ni un número tras "km", "cuadra", "block" o "paradero".
- Nombre y puerta pegados ("Olmos280") se separan cuando la palabra tiene cinco letras o más.
- Una letra con tilde que el sistema de origen perdió ya no parte la palabra en dos.

| Medición | Antes | Después |
|---|---:|---:|
| Direcciones oro y plata sin encontrar la calle | 1,822 | 1,638 |
| Validación cruzada, bien sin revisión (2,019 filas oro) | 66.2 % | 68.1 % |
| Miraflores, bien sin revisión (612) | 93.6 % | 94.8 % |
| Acierto de AUTO_ACCEPT | 98.3 % (759) | 98.1 % (797) |
| Set de oro (`make eval`) | 98.8 % dev, 99.2 % test | igual |

Las 15 aceptaciones automáticas equivocadas que quedan están bien leídas (calle y número correctos): el error es del punto, no del texto. De las 1,638 que siguen sin calle, la mayoría son calles que el mapa no tiene, direcciones de manzana y lote con una vía de referencia, o texto pegado sin espacios.


### Nombres pegados, iniciales y tres números seguidos (2026-12-30)

Revisión de las direcciones con GPS que seguían sin encontrar su calle (1,589 con el snapshot publicado). Cuatro de cada diez traen manzana y lote, y allí lo que se lee como calle es el nombre del pueblo o una vía de referencia; del resto, muchas son calles que el mapa no tiene. Lo que se podía recuperar solo con el texto:

- **Mismas letras, otros espacios.** "Monteverde" encuentra "Monte Verde", y el tipo de vía pegado ("CalleMonteverde") se separa del nombre. Coincidencia `JOINED`.
- **Iniciales y palabras recortadas.** "Ramiro C. Quispe" encuentra "Ramiro César Quispe" y "Circunv." encuentra "Circunvalación". Hacen falta dos palabras, siete letras en común y que al nombre oficial no le sobre más de una palabra. Coincidencia `ABBREVIATED`.
- **Tres números al final.** "… 450 450 303" y "… 610, 204, 204" son la puerta, a veces repetida, y el interior. Tras un tipo de vía, en "Calle 30 165 702" el primero es el nombre.
- **"No" como marca de número** ("No 496", "No.430") y **palabras pegadas con mayúscula en medio** ("RamiroQuispe").

Las dos coincidencias nuevas nunca dan AUTO_ACCEPT: aceptan con marca, como los errores de tipeo.

| Medición | Antes | Después |
|---|---:|---:|
| Direcciones oro y plata sin encontrar la calle | 1,589 | 1,454 |
| Validación cruzada, bien sin revisión (2,019 filas oro) | 68.1 % | 68.4 % |
| Miraflores, bien sin revisión (612) | 94.8 % | 94.8 % |
| Acierto de AUTO_ACCEPT | 98.1 % (797) | 98.1 % (799) |
| Set de oro, test | 99.2 % | 99.2 % |
| Set de oro, dev | 98.8 % | 98.7 % |

- La entrega cae a 40 m o menos de la calle encontrada en 78 % de las `JOINED` (119 direcciones) y 81 % de las `ABBREVIATED` (37). Las coincidencias que ya existían dan menos: 70 % por error de tipeo (504) y 65 % por nombre parcial (2,861). En las que caen lejos el nombre casi siempre es el correcto y falla el lugar: la calle se repite en el distrito o el mapa tiene solo un tramo.
- El set de oro dev pierde tres casos, los tres de una misma calle de OSM escrita con una mayúscula en medio de la palabra por error: el normalizador la parte en dos y el resolver la encuentra igual por `JOINED`.
- Quedan 1,454 sin calle. Lo que sigue ahí no sale del texto: hace falta que la calle esté en el mapa.
- Lince, con sus rangos por cuadra (`-lotes data/rangos/150116`) y estos cambios: 83.3 % bien sin revisión y 98.5 % de acierto en lo que pasa sin revisión (65 de 66), AUTO_ACCEPT 26 de 26. El único error queda a 55 m, en una interpolación ancha. Siguen siendo 78 filas, pocas para certificar.

### Lince: evidencia para certificar (2026-12-30)

Medido sin la certificación, con las anclas de GPS por coherencia y los rangos por cuadra del Instituto Catastral (`-gps-coherencia -lotes data/rangos/150116`). Las dos capas entraron al snapshot publicado después de esta medición (ver abajo).

| Medición | Lince | Miraflores (certificado) |
|---|---:|---:|
| Validación cruzada, GPS oro: filas | 78 | 612 |
| Bien resuelto sin revisión | 83.3 % | 94.8 % |
| Acierto de lo que pasa sin revisión | 98.5 % (65 de 66) | 99.8 % |
| AUTO_ACCEPT | 26 de 26 | 99.8 % (501) |
| Validación cruzada, oro y plata (`-verdad-plata`): filas | 436 | 2,485 |
| Acierto de lo que pasa sin revisión, oro y plata | 94.0 % (369) | 88.4 % (2,253) |
| Benchmark v2, holdout: MATCH correctos y equivocados | 306 y 10 | 1 equivocado en 483 casos |

- **Contra el oro** falla una dirección de 66, a 55 m: una interpolación entre los dos extremos del rango de su cuadra. Todo lo demás acierta (55 de 55).
- **Contra el oro y la plata** hay seis veces más filas, pero el GPS plata es menos preciso y cuenta como errores del servicio fallas de la verdad: en Miraflores las puertas del catastro, que contra el oro aciertan 100 %, contra la plata dan 85 %, con errores de kilómetros. Sirve para comparar distritos con la misma vara, no como acierto absoluto. Con esa vara Lince queda por encima de Miraflores.
- De los 21 errores de Lince contra la plata, 11 están entre 51 m y 93 m (la cuadra correcta, fuera del umbral de 50 m) y 10 a más de 100 m.
- **Benchmark v2 de Lince** (`data/private/benchmark_v2/lince_v2.json`, 78 referencias, 754 casos): en el holdout, 306 aciertos de 387 y 10 MATCH equivocados, que son las variantes de una sola dirección. En dev la dirección que falla es la misma de la validación cruzada, a 55 m.
- Lince no llega a la vara con la que entró Miraflores. Sus errores medidos contra el oro son de cuadra correcta a poco más de 50 m, no de calle equivocada. Certificarlo pide además publicar el snapshot con las dos capas.

### Snapshot publicado con coherencia de GPS y rangos de Lince (2026-12-30)

El archivo publicado es la versión `2026-12-31T024752Z`: GPS v4 con `-gps-coherencia`, catastro de Miraflores, rangos por cuadra de Lince (`-lotes data/rangos/150116`) y lotes de Villa El Salvador. Lince no se certificó: en el servicio sus direcciones no verificadas siguen en revisión, con mejor punto. El rollback es `lima.snap.2026-12-30T204156Z`.

Contra el anterior, en la partición test del GPS oro (621 filas), sin la certificación:

| | Anterior | Nuevo |
|---|---:|---:|
| AUTO_ACCEPT: filas y error | 218 y 1.8 % (4) | 242 y 2.1 % (5) |
| Hasta ACCEPT_FLAGGED: filas y error | 454 y 11.0 % | 466 y 9.9 % |
| Miraflores: sin revisión y acierto | 95.9 % y 100 % | 95.9 % y 100 % |
| Miraflores: AUTO_ACCEPT | 155, sin errores | 157, sin errores |
| Lince (28 filas): sin revisión y acierto | 71.4 % y 95.0 % | 85.7 % y 95.8 % |

Entran 24 aceptaciones automáticas nuevas y una falla, fuera de Miraflores, donde la certificación las manda a revisión.

### Vías del Instituto Catastral para las calles que faltan, en modo medición (2026-12-30)

Quedaban 1,453 direcciones con GPS sin encontrar su calle. Cuatro de cada diez traen manzana y lote; de las que tienen calle y número, tres de cada cuatro caen sobre una calle que en el mapa lleva otro nombre (en OSM muchas calles de urbanización llevan un número por nombre y los vecinos usan otro).

La capa "Vias LM" del ICL, la misma de los rangos por cuadra, trae nombre y trazo por tramo. En ocho distritos, el nombre escrito está en esa capa a 40 m o menos de la entrega en 142 de las 671 direcciones que no encontraban su calle, el 21 %. San Borja y San Isidro casi no tienen nombres en la capa (15 y 29 vías).

`iclfetch -vias <ubigeos>` baja los tramos con nombre de un distrito y los guarda como una vía por nombre en `data/vias/<ubigeo>/`. Con `snapshotbuild -vias` (y `accuracy -vias`) entran como las vías del catastro de Miraflores, comparando cada tramo por separado: solo se suman los que no tienen cerca una calle de OSM con un nombre de las mismas palabras. No traen numeración.

Medido con siete distritos (Surco, Ate, San Borja, San Martín de Porres, San Miguel, San Isidro y Los Olivos), sobre las mismas capas del snapshot publicado:

| | Sin vías | Con vías |
|---|---:|---:|
| Calles en el snapshot | 30,988 | 34,681 |
| Direcciones oro y plata sin encontrar la calle | 1,453 | 1,283 |
| Validación cruzada: bien sin revisión | 68.6 % | 68.7 % |
| Sin revisión y su acierto | 75.7 % y 90.6 % | 76.0 % y 90.4 % |
| AUTO_ACCEPT | 98.1 % (803) | 98.1 % (802) |
| Miraflores | 94.8 % y 99.8 % | igual |
| Ate (61): bien sin revisión | 23.0 % | 26.2 % |
| San Martín de Porres (53) | 43.4 % | 45.3 % |
| Santiago de Surco (192) | 65.6 % | 65.1 % |

- Encuentran su calle 170 direcciones más, pero el acierto casi no se mueve: una calle sin numeración ubica la dirección a nivel de calle, y eso va a revisión. La ganancia es para el operador, que ya recibe la calle correcta, y para el cargador de GPS, que deja de descartar 170 entregas por no encontrar la calle.
- En Surco hay una dirección más que pasa sin revisión y falla.
- Con las vías de Miraflores (que ya tiene las de su municipalidad) se perdían tres aceptaciones automáticas: no se usan ahí.
- La construcción del snapshot tarda el doble (de 50 s a casi 2 min).
- El snapshot publicado no incluye esta fuente. La capa no publica términos de uso.
