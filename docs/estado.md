# Estado del plan

Corte: 2026-10-24. Referencia: `docs/plan.md`.

## Resumen

El MVP está construido de punta a punta en su versión inicial: normalizador, resolver, API, cola de revisión con mapa y ciclo de verificación. El error real ya está medido contra el GPS de entrega de producción (ADR 0005). **Lo que falta no es código: son las decisiones de la Fase 0** (sobre todo el error máximo aceptado) **y operadores reales.** Sin eso no se puede cerrar G2 ni G5.

| Fase | Estado | Compuerta |
|---|---|---|
| F0 Línea base y decisiones | Parcial | **Bloqueada**: faltan decisiones de negocio |
| F1 Normalizador y dataset de oro | Hecha (v0.9.0) | G1 cumplida en sintético (99.2 %); en real, 75.6 % en test sobre 45 filas con etiquetas sin revisión humana completa |
| F2 Datos, snapshot y resolver | Hecha (v0) | Medida contra GPS oro: 0 % de error en AUTO_ACCEPT y 5.7 % en ACCEPT_FLAGGED (301 filas). **Falta fijar el error máximo** (F0) para darla por cumplida |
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
- **Verdad de coordenadas:** GPS de entrega de producción importado (ADR 0005): 301 direcciones oro y 1,844 plata. `geoeval` mide el error por decisión, precisión y flag, la calibración del score y la curva riesgo-cobertura; `anchoreval` mide la ubicación reservando anclas.
- **Calidad:** CI con formato, `vet`, pruebas (incluida la integración con PostGIS), compuerta del dataset de oro y construcción de la imagen. Hook de pre-commit contra fugas de la muestra real.

## Medición contra GPS de entrega

`go run ./cmd/geoeval -golden data/private/golden_gps_v2.csv -quality oro -split all` (snapshot del 2026-10-16, 301 direcciones oro):

| Se acepta sin revisión | Cobertura | Error según umbral |
|---|---:|---:|
| Solo AUTO_ACCEPT | 9.6 % | 0.0 % |
| AUTO_ACCEPT y ACCEPT_FLAGGED | 67.8 % | 4.9 % |

- En la partición test (97 filas, nunca usadas como anclas) los números se sostienen: 0 % en AUTO_ACCEPT y 3.6 % en ACCEPT_FLAGGED.
- La verdad plata (1,844 filas) da errores mucho mayores en ACCEPT_FLAGGED (28.5 % en test). Sirve para encontrar casos, no para medir: buena parte de su error es del GPS, marcado desde otro punto.
- **El score no es una probabilidad.** Con score 1.00 acierta el 88 %; con 0.80-0.90, el 82 %. La decisión discrimina mejor que el score. Para calibrarlo hace falta más verdad oro.
- Ningún flag de ACCEPT_FLAGGED concentra el error: el peor (`ABBREVIATION_EXPANDED`) falla en el 9.8 % de 41 filas. Endurecer reglas con 301 filas sería sobreajuste.

## Bloqueos (no dependen del código)

1. **Decisiones de la Fase 0:**
   - el error máximo aceptado por nivel de precisión: con él se decide si ACCEPT_FLAGGED (4.9 % de error, 58 puntos más de cobertura) puede pasar sin revisión;
   - quién opera la cola y con qué capacidad;
   - la nube y la región;
   - la comparación contra geocoders comerciales (requiere cuentas y presupuesto);
   - la confirmación del uso de ChatGPT con las direcciones de la muestra.
2. **Más verdad oro:** 301 direcciones alcanzan para medir por decisión, no por distrito ni para calibrar el score. Hace falta otro periodo de GPS de entrega.
3. **Revisión humana del etiquetado:** las 16 dudas en `data/private/dudas_etiquetado_v1.xlsx`.
4. **Segunda muestra real**, de otro periodo, para medir el parseo sin el sobreajuste de la primera.
5. **Mapa base con licencia para producción:** el admin usa teselas de OSM, que solo sirven para desarrollo.

## Riesgos abiertos

- La cobertura de AUTO_ACCEPT es baja: 9.6 % contra el GPS oro. Con ACCEPT_FLAGGED llega al 68 %; que pase sin revisión es una decisión de negocio, no técnica.
- En la periferia, OSM tiene pocas calles y pocas anclas. Ahí habrá más revisión hasta que el admin complete los datos.
- El admin enlaza a Google Maps y Street View para mirar; sus términos no permiten copiar coordenadas. La guía de operadores lo prohíbe, pero no hay control técnico.
