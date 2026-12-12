# ADR 0007 - La numeración municipal del catastro como anclas

**Estado:** aceptado

**Contexto.** En Miraflores, los errores que quedaban tras corregir el parseo eran interpolaciones de 50 a 100 m en calles con pocos números de puerta (OSM tiene pocos `addr:*` y el GPS de entrega cubre solo las direcciones con pedidos). La Municipalidad de Miraflores publica su catastro en un GeoServer (`geoserver.miraflores.gob.pe:8443`, también en GEOIDEP): la capa `tg_numeracion` tiene 33,957 números de puerta, cada uno como un trazo sobre la fachada, con código de vía, manzana y lote; la capa `tg_vias_principales` da el nombre de cada código de vía. No trae datos personales.

Los términos de GEOIDEP - GEOPERÚ (https://www.geoidep.gob.pe/static/docs/terminos_condiciones.pdf) permiten reutilizar los datos para crear servicios de valor añadido, manteniendo la transparencia sobre la fuente (punto 7); piden citar la licencia del proveedor y a GEOPERÚ en cualquier producto derivado (punto 6.b) y prohíben afectar la disponibilidad de los servicios (punto 5.a). El servidor declara `Fees: NONE` y `AccessConstraints: NONE`.

**Decisión.**

1. `cmd/catastrofetch` descarga la numeración y las vías en páginas de 1,000 con pausa entre páginas, a `data/catastro/<ubigeo>/` (no se versiona, como `data/osm/`).
2. `snapbuild` suma cada número de una puerta principal y sin letra como ancla de la calle del snapshot con el mismo nombre; si el nombre no coincide (el catastro usa el nombre completo: "Av. José A. Larco"), la calle cercana cuyas palabras están todas en el otro nombre. El número de catastro reemplaza al ancla de OSM con el mismo número. El GPS de entrega y los pines de operador siguen por encima.
3. Las vías del catastro que OSM no tiene (ni con el mismo nombre ni, cerca, con un nombre de las mismas palabras y la misma clase de vía) entran como calles con su trazo. El nombre oficial de cada vía queda como alias de su calle y se quita como alias de cualquier otra calle del distrito: un nombre antiguo en OSM no compite con el vigente.
4. El snapshot lleva la atribución en `meta.source_catastro`. Cualquier producto que muestre o entregue estos datos cita a la Municipalidad de Miraflores y a GEOPERÚ.
5. Los datos del catastro no se suben a OpenStreetMap: eso necesitaría un permiso explícito compatible con la ODbL.

**Consecuencias.**

- Miraflores, validación cruzada contra 612 direcciones con GPS oro: lo resuelto bien sin revisión sube del 78.3 % al 90.8 % y el acierto de lo que pasa sin revisión, del 97.0 % al 99.8 %.
- La calidad depende de la municipalidad. Hay que volver a descargar de vez en cuando y medir antes de publicar.
- El punto 5 de los términos habla de uso "para fines de apoyo a la gestión pública, investigación y análisis territorial" y el punto 7 permite servicios de valor añadido. Antes de usarlo con clientes externos conviene confirmarlo por escrito con la municipalidad.
- Otros distritos que publiquen su numeración se suman con otro directorio en `-catastro`, sin código nuevo si las capas tienen la misma forma.
