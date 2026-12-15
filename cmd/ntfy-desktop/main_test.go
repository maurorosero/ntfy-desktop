// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"os"
	"testing"
)

// TestMain fija el idioma de las pruebas en inglés.
//
// Los tests de este paquete comparan lo que el programa escribe contra las
// cadenas del catálogo fuente, que está en inglés. Sin esto heredan el idioma
// de la máquina: con LANG=es_PA.UTF-8 el binario responde en español y la
// suite falla sin que haya nada roto. Un test que depende del entorno de quien
// lo corre no verifica nada.
//
// El catálogo traducido se prueba donde corresponde: en internal/i18n, con un
// traductor creado a propósito para cada idioma.
func TestMain(m *testing.M) {
	// detectLocale mira LC_ALL, después LC_MESSAGES y por último LANG.
	os.Setenv("LC_ALL", "C")
	os.Unsetenv("LC_MESSAGES")
	os.Setenv("LANG", "C")

	os.Exit(m.Run())
}
