"""Filler passages for the scale runs, generated at run time from a fixed seed and never stored.

Subjects (libraries, farms, museums, sports clubs...) are outside the corpus, so a filler passage should not answer a
benchmark query. Many fillers share a sentence frame: the vector space has dense clusters, as boilerplate text does.
"""
import random

WHO = ["La biblioteca municipal", "El club de remo", "La escuela de música", "El museo del ferrocarril", "La asociación de vecinos",
       "El huerto comunitario", "La coral del pueblo", "El observatorio astronómico", "La peña ciclista", "El refugio de montaña",
       "La granja escuela", "El cineclub", "La cofradía de pescadores", "El vivero forestal", "La ludoteca", "El club de ajedrez",
       "La banda de gaitas", "El centro de buceo", "La compañía de teatro", "El albergue juvenil"]
WHERE = ["de Valdehiguera", "de Torrelamora", "de Fuente Jaralta", "de Rocamadera", "de Costa Umbría", "de Peñanieve", "de Llanoverde",
         "de Aldearroyo", "de Cabo Ceniza", "de Montecierzo", "de Ribaluenga", "de Solana Parda"]
WHAT = ["una exposición de mapas antiguos", "un concurso de tortillas", "una travesía a nado", "un taller de encuadernación", "un recital de arpa",
        "una suelta de mariposas", "una lectura de poemas", "un torneo para principiantes", "una visita a las cuevas", "una cata de mieles",
        "un curso de astronomía", "una ruta de setas", "una muestra de bonsáis", "un ciclo de cine mudo", "una carrera de sacos",
        "un mercadillo de juguetes", "una noche de cuentos", "un encuentro de acordeonistas", "una siembra de encinas", "una regata de maquetas"]
WHEN = ["el primer sábado de {m}", "a finales de {m}", "la segunda semana de {m}", "un domingo de {m}", "a mediados de {m}"]
MONTH = ["enero", "febrero", "marzo", "abril", "mayo", "junio", "julio", "agosto", "septiembre", "octubre", "noviembre", "diciembre"]
TAIL = ["Habrá chocolate caliente para los asistentes.", "Si llueve, se celebrará en el pabellón.", "Conviene llevar ropa cómoda y una cantimplora.",
        "El año pasado participaron {n} vecinos.", "Las fotografías se expondrán en la plaza.", "La entrada cuesta {n} céntimos y los niños no pagan.",
        "Se sortearán {n} macetas de albahaca.", "El pregón correrá a cargo de una apicultora.", "Un grupo de dulzainas cerrará la jornada.",
        "Quedan {n} sillas libres junto al escenario.", "La subida dura unas {n} vueltas de reloj de arena.", "Los gatos del barrio también están invitados."]
FRAMES = ["{who} {where} organiza {what} {when}. {tail}", "{when_c}, {who_l} {where} prepara {what}. {tail}",
          "Ya se conoce el cartel {where_x}: {who_l} anuncia {what} {when}. {tail}", "{who} {where} aplaza {what}, prevista al principio para {m}. {tail}",
          "Más de {n} personas disfrutaron con {what} que montó {who_l} {where} {when}. {tail}", "{who} {where} busca voluntarios para {what}. {tail}"]


def filler(n, seed=20270104):
    r = random.Random(seed); seen = set(); out = []
    while len(out) < n:
        who, m = r.choice(WHO), r.choice(MONTH)
        when = r.choice(WHEN).format(m=m)
        where = r.choice(WHERE)
        t = r.choice(FRAMES).format(who=who, who_l=who[0].lower() + who[1:], where=where, where_x=where, what=r.choice(WHAT), when=when,
                                    when_c=when[0].upper() + when[1:], m=m, n=r.randint(12, 480), tail=r.choice(TAIL).format(n=r.randint(12, 480)))
        if t not in seen:
            seen.add(t); out.append(t)
    return out


if __name__ == "__main__":
    for t in filler(10):
        print(t)
