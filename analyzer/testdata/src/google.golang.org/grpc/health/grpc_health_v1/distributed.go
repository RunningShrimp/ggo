package health

import "google.golang.org/grpc"

type HealthServer interface{ Check() }

func RegisterHealthServer(*grpc.Server, HealthServer) {}
