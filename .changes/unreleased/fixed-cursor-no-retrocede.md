El cursor de lectura ya no retrocede, y un mensaje anterior al cursor no se notifica.

El servidor contesta con **toda** la caché del topic cuando el `since` que recibe no está en ella —un id vencido, por ejemplo—, en vez de dar un error. Los mensajes volvían así al cliente como si fueran nuevos, y como al procesarlos el cursor se movía hacia atrás, el punto de reanudación quedaba envejecido y cada reconexión volvía a empezar desde ahí. Con `cache-duration` de 48 horas, eso es el topic entero.

Ahora el cursor sólo avanza, y lo que llega con hora anterior al cursor se descarta sin notificar ni guardar.

Verificado contra el servidor real con el cursor apuntado a un id inexistente: el servidor volcó la caché y el cliente no mostró nada.
