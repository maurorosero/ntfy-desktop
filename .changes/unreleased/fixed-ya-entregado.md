Un mensaje ya entregado no se vuelve a mostrar, aunque el historial se haya vaciado desde el menú.

La suscripción de ntfy contesta con todo lo que comparte el segundo del `since` —y con el topic entero cuando no puede resolver el id—, así que al reconectar volvían mensajes ya vistos. Hasta ahora los frenaba el historial, que es justo lo que el menú puede vaciar: al limpiarlo, la próxima reconexión los mostraba otra vez.

El cliente ahora guarda aparte los identificadores que ya entregó, sin depender del historial, y el historial que exista al arrancar se marca como entregado para que la primera conexión tras actualizar tampoco repita.
