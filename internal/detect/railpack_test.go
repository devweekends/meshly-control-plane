package detect

import "testing"

// What Railpack 0.43 actually chose for apps made by each framework's own
// generator, copied from its build logs (the builder comparison of 2026-11-06).
// A build command of "" means it ran none. If this fails after a rules change,
// the prediction no longer says what the build will do.
func TestMatchesRailpack(t *testing.T) {
	lock := "{}"
	cases := []struct {
		name         string
		repo         mapRepo
		kind         string
		build, start string
		static       bool
	}{
		{
			name: "express-generator",
			repo: mapRepo{
				"package.json":      `{"name":"express","private":true,"scripts":{"start":"node ./bin/www"},"dependencies":{"cookie-parser":"~1.4.4","debug":"~2.6.9","express":"~4.16.1","http-errors":"~1.6.3","morgan":"~1.9.1"}}`,
				"package-lock.json": lock,
				"bin/www":           "var port = normalizePort(process.env.PORT || '3000');",
				"app.js":            "var express = require('express');",
			},
			kind: KindBackend, start: "npm run start",
		},
		{
			name: "nest new",
			repo: mapRepo{
				"package.json":      `{"name":"nest","scripts":{"build":"nest build","start":"nest start","start:dev":"nest start --watch"},"dependencies":{"@nestjs/common":"^11","@nestjs/core":"^11"},"devDependencies":{"@nestjs/cli":"^11"}}`,
				"package-lock.json": lock,
				"src/main.ts":       "await app.listen(process.env.PORT ?? 3000);",
			},
			kind: KindBackend, build: "npm run build", start: "npm run start",
		},
		{
			name: "create-next-app",
			repo: mapRepo{
				"package.json":      `{"name":"next","scripts":{"dev":"next dev","build":"next build","start":"next start"},"dependencies":{"next":"16.4.0","react":"19"}}`,
				"package-lock.json": lock,
				"next.config.ts":    "const nextConfig = {}; export default nextConfig;",
			},
			kind: KindFullstack, build: "npm run build", start: "npm run start",
		},
		{
			name: "create-vite react-ts",
			repo: mapRepo{
				"package.json":      `{"name":"vite","scripts":{"dev":"vite","build":"tsc -b && vite build","lint":"eslint .","preview":"vite preview"},"dependencies":{"react":"^19"},"devDependencies":{"vite":"^8"}}`,
				"package-lock.json": lock,
				"vite.config.ts":    "export default defineConfig({ plugins: [react()] })",
				"index.html":        "<!doctype html>",
			},
			kind: KindFrontend, build: "npm run build", static: true,
		},
		{
			name: "django startproject",
			repo: mapRepo{
				"requirements.txt":   "Django>=5.2,<6\ngunicorn>=23\n",
				"manage.py":          "#!/usr/bin/env python",
				"mysite/settings.py": "DEBUG = True",
				"mysite/wsgi.py":     "application = get_wsgi_application()",
			},
			kind: KindBackend, start: "python manage.py migrate && gunicorn --bind 0.0.0.0:${PORT:-8000} mysite.wsgi:application",
		},
		{
			name: "rails new",
			repo: mapRepo{
				"Gemfile":   "source \"https://rubygems.org\"\ngem \"rails\", \"~> 8.1\"\n",
				"config.ru": "run Rails.application",
			},
			kind: KindBackend, build: "bundle exec rake assets:precompile", start: "bundle exec bin/rails server -b 0.0.0.0 -p ${PORT:-3000}",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := app(t, run(t, c.repo), "")
			if a.Build != c.build || a.Start != c.start || a.Static != c.static || a.Kind != c.kind {
				t.Fatalf("predicted build %q, start %q, static %v, kind %s; Railpack did build %q, start %q, static %v (want kind %s)",
					a.Build, a.Start, a.Static, a.Kind, c.build, c.start, c.static, c.kind)
			}
			if a.Port != DefaultPort {
				t.Fatalf("all of these listened on $PORT; predicted %d", a.Port)
			}
		})
	}
}
