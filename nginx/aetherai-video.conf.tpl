# AetherAI Video Service reverse proxy
# Placeholder __DOMAIN__ is replaced by deploy.sh.

server {
    listen 80;
    listen [::]:80;
    server_name __DOMAIN__;

    # certbot writes ACME challenges here; everything else redirects to HTTPS.
    location /.well-known/acme-challenge/ {
        root /var/www/html;
    }

    location / {
        return 301 https://$host$request_uri;
    }
}

server {
    listen 443 ssl http2;
    listen [::]:443 ssl http2;
    server_name __DOMAIN__;

    # Large video chunks — generous cap above the configured chunk size.
    client_max_body_size 20m;
    client_body_timeout 120s;
    send_timeout 120s;

    # TLS (written by certbot; safe defaults until certs land)
    ssl_certificate     /etc/letsencrypt/live/__DOMAIN__/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/__DOMAIN__/privkey.pem;
    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_prefer_server_ciphers on;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_request_buffering off;
        proxy_read_timeout 120s;
    }
}
