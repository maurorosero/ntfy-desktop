Cada topic tiene su propia suscripción, con su propio cursor. La suscripción de ntfy acepta un solo `since` y ese valor pertenece a un topic: compartirlo hacía que el servidor contestara los demás desde el principio de su caché, así que al reiniciar o reconectar llegaban mensajes ya entregados. Se veía poco mientras el historial los descartaba; al vaciarlo desde el menú, se volvían a notificar todos.

Verificado con dos topics en ntfy.sh y el historial vacío: dos reanudaciones, una por topic y con su propio cursor, y ninguna notificación.

El botón Reconnect del menú ahora avisa a todas las suscripciones: antes era un canal que despertaba a una sola, y con una suscripción por topic se habría quedado corto.

El historial tampoco guarda dos veces el mismo mensaje: una copia idéntica se descarta y una distinta —marcada como leída, por ejemplo— se sigue escribiendo, que es como el archivo persiste los cambios.

Y el demonio anunciaba la reanudación dos veces en el arranque: el bloque que la calculaba antes del bucle quedó sin uso.
