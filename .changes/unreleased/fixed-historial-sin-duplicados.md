El historial no guarda dos veces el mismo mensaje: cuando la suscripción vuelve a entregar lo que ya tenía, la copia idéntica se descarta y el archivo deja de llenarse de repetidos.

`state.Resume` con varios topics devuelve la marca de tiempo del cursor más viejo en lugar de su identificador, que pertenece a un solo topic.

Y el demonio anunciaba la reanudación dos veces en el arranque: el bloque que la calculaba antes del bucle quedó sin uso.
