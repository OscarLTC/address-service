# Guía de operadores

Cómo resolver un ticket de la cola de revisión y cómo completar calles en el editor. Cada pin que guardas se vuelve la coordenada oficial de esa dirección y un punto de apoyo para ubicar a sus vecinas. Un pin mal puesto hace daño dos veces.

## Qué punto es el correcto

**El pin va en la puerta de la dirección, sobre la vereda de la calle que dice la dirección.** Es donde se detiene el repartidor.

| Caso | Dónde va el pin |
|---|---|
| Casa con número de puerta | En la puerta, del lado de la calle donde está ese número |
| Edificio o condominio | En el ingreso principal sobre la calle de la dirección, no en el centro del edificio. El departamento, piso o interior no mueve el pin |
| Esquina | Sobre la calle que nombra la dirección, aunque la puerta dé a la otra calle. Si la dirección no dice cuál, escala |
| Manzana y lote (Mz/Lt) | En el frente del lote. Si no ves el lote, usa **Irresoluble** con el motivo: no lo pongas en el centro de la manzana |
| Mercado, galería, centro comercial | En el ingreso más cercano al puesto o la tienda; si no sabes cuál es, en el ingreso principal |
| Solo calle, sin número | Lo que vale es elegir la calle correcta entre las candidatas. Usa la sugerencia y no la muevas a una puerta cualquiera: sería inventar un número |

No pongas el pin en el centro de la calzada, de la manzana ni del distrito. Si dudas entre dos puntos a más de una cuadra de distancia, no elijas: escala.

## Resolver un ticket

1. **Lee el texto original y el normalizado.** Fíjate en el motivo y los flags: dicen por qué llegó a la cola (calle ambigua, sin número, varias calles homónimas, auditoría contra GPS).
2. **Elige la calle candidata correcta.** Si hay homónimas, decide por el distrito, la urbanización o la referencia. Elegir la calle importa: si el nombre escrito no es el oficial, esa calle lo recibe como alias candidato.
3. **Ubica la puerta.**
   - **Usar sugerencia** pone el pin donde los números vecinos ubican el número del ticket. Revísala igual: es un punto de partida.
   - **Ver la calle** (o clic derecho en el editor) abre Street View para ver la fachada y los números.
   - **Buscar en Google Maps** sirve para *mirar*: reconocer el lugar, el negocio o el nombre de una urbanización. **No copies coordenadas de Google Maps ni de otro servicio**: sus términos no permiten reutilizarlas. El pin se pone a mano en nuestro mapa.
4. **Arrastra el pin hasta la puerta** y pulsa **Guardar pin**.

### Si es un ticket de auditoría

El punto negro es la referencia (GPS de entrega u otra fuente) y el resolver respondió lejos de ella. Cualquiera de los dos puede estar mal: el GPS se marca a veces desde la moto o desde otra entrega. Pon el pin en la puerta real, no en el punto negro.

## Las alertas al guardar

Si el pin tiene alertas, la pantalla te pide confirmarlo. Antes de confirmar, revisa:

| Alerta | Qué significa | Qué revisar |
|---|---|---|
| `PIN_OUTSIDE_DISTRICT` | El pin está fuera del distrito del ticket | El distrito escrito puede estar mal (pasa en límites como Surco y Surquillo), o el pin está en la calle homónima del distrito vecino |
| `PIN_FAR_FROM_STREET (N m)` | El pin está a más de 100 m de la calle elegida | Que elegiste la calle correcta y que el pin no quedó en la paralela |
| `PIN_FAR_FROM_NUMBER (N m)` | Los números vecinos de esa calle ubican este número a más de 150 m del pin | Que el número del ticket es el de la puerta y no el del interior o del lote; que no estás en otra cuadra. Si estás seguro, confirma: también puede estar mal un número vecino |

Confirmar una alerta queda registrado en la auditoría con tu nombre.

## Irresoluble y Escalar

- **Irresoluble**: no hay forma de ubicar la dirección con lo que dice (texto corrupto, solo una referencia, un lote que no se ve). La nota es obligatoria y debe decir por qué, por ejemplo: "solo dice 'frente al parque', sin calle".
- **Escalar**: crees que se puede resolver, pero necesitas que lo vea un revisor (dos lugares posibles, distrito contradictorio, calle que no existe en el mapa). Deja en la nota qué viste.

## Puertas de GPS

El botón **Puertas de GPS** abre la lista de puertas que marcó un repartidor al entregar y que los números vecinos de la calle no confirman. Cada una es una pregunta de sí o no: ¿ese número está donde cayó el punto rojo?

1. **Mira el mapa.** La calle está resaltada y los números que ya se conocen alrededor aparecen como etiquetas grises. Si los vecinos suben o bajan en otro sentido, el punto está mal.
2. **Mira la fachada** con **Ver la calle** (tecla V) y busca el número.
3. **Decide:**
   - **Sí, es aquí** (tecla S): ves el número en esa puerta, o una o dos puertas más allá en la misma cuadra y del mismo lado.
   - **No es aquí** (tecla N): el número está en otra cuadra, en la vereda de enfrente o en otra calle.
   - **No se ve** (tecla X): no hay imagen de la calle, la fachada no tiene número o no alcanzas a leerlo. No adivines: una puerta sin decidir no hace daño; una mal confirmada sí.

Después de cada decisión se abre la puerta siguiente, que suele ser de la misma calle. Las decisiones entran al resolver con el snapshot siguiente: una puerta confirmada pasa a ser un número conocido de su calle y ayuda a ubicar a sus vecinas; una rechazada deja de usarse.

Si te equivocaste, elige **Confirmadas**, **Rechazadas** o **No se ve** en la lista, abre la puerta y pulsa **Volver a la cola**.

No muevas el punto ni lo corrijas aquí: si ves el número en otro lugar, rechaza la puerta y, si quieres, ponlo con **Número de puerta** en el editor de calles.

## Editor de calles

Completa las calles que el mapa conoce mal. Lo que guardas se ve de inmediato en el editor y en las sugerencias, y entra al resolver con el snapshot siguiente.

- **Marcar cuadra**: haz clic sobre una cuadra y escribe su centena (cuadra 12 = números del 1200 al 1299). Con dos cuadras marcadas en una calle, las demás se numeran solas. Marca primero las cuadras de los extremos y verifica en Street View.
- **Número de puerta**: haz clic en una puerta que veas con claridad y escribe su número. Pocos números bien puestos valen más que muchos dudosos.
- **Trazar calle**: solo para calles que faltan en el mapa. Marca puntos a lo largo del eje de la calle y pulsa **Terminar trazo**. Revisa la lista del distrito antes de trazar, para no trazarla dos veces.

Cada edición tiene un enlace **quitar**. Úsalo si te equivocaste: lo quitado deja de contar en el editor de inmediato.

## Lo que no hay que hacer

- Guardar un pin "aproximado" para sacar el ticket de la cola. Es mejor escalar.
- Confirmar alertas sin mirarlas.
- Copiar coordenadas de Google Maps, Waze u otro servicio.
- Usar el texto de la dirección o los datos del cliente fuera del admin.
