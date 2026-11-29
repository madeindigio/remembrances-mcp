---
title: "Remembrances 3.1: todo lo nuevo desde la 1.19"
linkTitle: "Versión 3.1"
date: 2026-11-29
categories: [release]
tags: [release, actualización, modo-equipo, base-de-conocimiento]
description: "Una memoria compartida con tu equipo, una base de conocimiento más lista, notas largas recordadas enteras y una instalación más sencilla."
---

Hace tiempo que no publicábamos novedades. En este tiempo Remembrances ha pasado
de la 1.19 a la **3.1**, y la forma en que tu agente de IA recuerda las cosas ha
cambiado mucho. Esto es lo que vas a notar, sin entrar en detalles técnicos.

## Una sola memoria para todo el equipo

Hasta ahora cada persona tenía su propia memoria. Con el **modo equipo**, todo
el equipo puede usar la misma: lo que aprende un agente el lunes, el agente de
un compañero lo puede usar el martes. Cada persona entra con su propia clave,
así que siempre se sabe quién guardó qué.

El modo equipo es opcional. Si trabajas solo, no cambia nada para ti.

[Cómo activar el modo equipo]({{< relref "/docs/team-mode" >}})

## Una base de conocimiento que se mantiene ordenada

Tus notas y documentos en Markdown son ahora mucho más útiles:

- **Etiquetas.** Etiqueta documentos (por ejemplo `proyectos/web`) y busca solo
  dentro de una etiqueta.
- **Enlaces entre notas.** Escribe `[[otra nota]]` y el agente puede seguir el
  enlace, ver qué notas apuntan a un documento y encontrar otros relacionados.
- **Fechas.** Pide primero los documentos más recientes, o solo los que han
  cambiado este mes.
- **Documentos obsoletos.** Marca un documento como obsoleto o sustituido por
  otro más nuevo. Tu agente deja de usarlo, así no repite información antigua.
- **Notas sin fichero.** Tu agente puede guardar un documento directamente en la
  memoria cuando no hay una carpeta donde escribirlo.
- **Documentos completos.** Al pedir un documento ahora recibes el documento
  entero, no solo el primer trozo.

[Guía de la base de conocimiento]({{< relref "/docs/tools-kb" >}})

## Las notas largas se recuerdan enteras

Antes, una nota larga podía quedarse cortada al guardarla, y un detalle del
final se perdía con facilidad. Ahora cuenta cada palabra: las notas y eventos
largos se dividen en partes y la búsqueda encuentra la nota por la parte que
mejor encaja. Ese detalle al final de un resumen de reunión de tres páginas
vuelve a aparecer.

## Usa el modelo que prefieras, sin sustos

Puedes elegir otro modelo para entender el texto (local, Ollama u OpenAI).
Remembrances comprueba que el modelo encaja con la memoria que ya tienes. Si
cambias a uno incompatible, te avisa en el momento y te da un comando sencillo
para convertir tu memoria, en lugar de devolver malos resultados sin decir nada.

## Más fácil de instalar, nada más que poner en marcha

La base de datos viene incluida y se ha actualizado a una versión más nueva y
rápida. Sigue sin hacer falta instalar ni mantener nada más: una descarga y
listo. Además hay versiones nuevas para ordenadores con tarjeta gráfica o chip
de IA de Intel, que hacen más rápido el modelo local.

## Más seguro de serie

- Si abres Remembrances a tu red, ahora pide una clave. No acepta conexiones
  anónimas desde otros ordenadores.
- Cada equipo u organización solo ve sus propios recuerdos y proyectos de
  código.

## Otras mejoras

- La búsqueda de código entiende más lenguajes, COBOL incluido.
- Tu agente puede trabajar por su nombre con las personas y cosas de su grafo de
  memoria.
- Las búsquedas devuelven exactamente el número de resultados que pides.
- Web y documentación nuevas, más fáciles de leer en cualquier dispositivo.

## Si vienes de una versión anterior

Si empiezas de cero, instala y listo. Si ya tienes recuerdos de la versión 1.x o
2.x, se conservan: la [guía de inicio]({{< relref "/docs/getting-started" >}})
explica el único paso necesario para pasarlos a la nueva base de datos.

[Ver todas las versiones](https://github.com/madeindigio/remembrances-mcp/releases)
