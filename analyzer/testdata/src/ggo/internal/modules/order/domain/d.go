package domain

import "ggo/contrib/obs/prom" // want `business domain/app must not import contrib package`

func Run() { prom.Inc() }
