# Adapter wiring for the contrib/CATALOG.md allowlist

| Module | Constructor | Suite | Before host.New |
| --- | --- | --- | --- |
| transport/connect | adapter.New(adapter.WithAuthenticator(auth), adapter.WithProcedurePolicy("/pkg.Svc/Method", adapter.ProcedurePolicy{Policy: contract.PolicyRequireAuth})) | host.Suite{host.WithTransports(srv)} | if err := dep.Mount(srv, pattern, handler); err != nil { return err } |
| transport/grpc | adapter.New(adapter.WithAddr("127.0.0.1:9090"), adapter.WithRegister(register), adapter.WithVerifier(adapter.AuthenticatorAdapter(auth)), adapter.WithMethodPolicy(fullMethod, policy)) | host.Suite{host.WithTransports(dep)} | |
| data/pgx | adapter.New(adapter.WithDSN(dsn)) | host.Suite{host.WithComponents(dep)} | |
| obs/otel | adapter.NewProvider(ctx, adapter.WithServiceName(service)) | host.Suite{host.WithComponents(dep)} | |
| obs/prom | adapter.NewMetrics(adapter.WithGoCollectors(true)) | host.Suite{host.WithTransports(srv)} | srv.Raw("GET", "/metrics", dep.Handler(), httpx.RequireAuth()) |
| config/yaml | adapter.NewFileSource(adapter.WithRoot(dir), adapter.WithFile("app.yaml")) | host.Suite{host.WithConfigSource(dep), host.WithConfigHandler(applyConfig)} | // Optional atomic K8s volume watch: adapter.NewK8sSource(adapter.WithK8sMountDir(dir), adapter.WithK8sFile("app.yaml")) |
| auth/oidc | adapter.NewVerifier(adapter.WithIssuer(issuer), adapter.WithAudience(audience), adapter.WithJWKSURL(jwksURL)) | host.Suite{host.WithComponents(dep), host.WithTransports(srv)} | srv, err := httpx.New(httpx.WithAuthVerifier(dep)); if err != nil { return err } |
| openapi | adapter.NewHandler(adapter.WithServer(srv), adapter.WithTitle(service)) | host.Suite{host.WithTransports(admin)} | admin.Raw("GET", "/docs/openapi.json", dep, httpx.RequireAuth()) |
| resilience/redis | adapter.New(adapter.WithAddr(addr), adapter.WithRate(100), adapter.WithBurst(10)) | host.Suite{host.WithComponents(dep)} | |
| config/nacos | adapter.New(adapter.WithClient(configClient), adapter.WithDataID(dataID)) | host.Suite{host.WithConfigSource(dep), host.WithConfigHandler(applyConfig), host.WithComponents(dep)} | |
| registry/nacos | adapter.New(adapter.WithClient(namingClient)) | host.Suite{host.WithComponents(dep), host.WithRegistry(dep, instance)} | |
| registry/etcd | adapter.New(adapter.WithEndpoints(addr)) | host.Suite{host.WithComponents(dep), host.WithRegistry(dep, instance)} | |
| resilience/sentinel | adapter.New(adapter.WithRuleSource(src)) | host.Suite{host.WithComponents(dep)} | |
| broker/nats | adapter.New(adapter.WithURL(url)) | host.Suite{host.WithTransports(dep)} | |
| broker/kafka | adapter.New(adapter.WithBrokers(addr), adapter.WithConsumerGroup(group)) | host.Suite{host.WithTransports(dep.AsWorkerTransport())} | |
