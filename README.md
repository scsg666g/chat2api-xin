# lq-cpa

独立的 CPA 账号同步界面。它通过本机 ChatGPT2API（8001）的 API 对比和导入账号，在 8002 提供 HTTPS 界面。管理员使用 8001 的管理员密钥登录。

## 部署

- 使用 Python 3.11 或更新版本，将源码部署到 /www/st/lq-cpa。
- 参考 login.example.json，在 /etc/lq-cpa/login.json 写入已授权的 8001 管理员密钥和 CPA 连接。该文件仅 root 可读。
- 将 HTTPS 证书放到项目目录的 server.crt，私钥放到 /etc/lq-cpa/server.key。使用能匹配访问地址的证书。
- 将 lq-cpa.service 安装到 /etc/systemd/system，运行 systemctl daemon-reload，再运行 systemctl enable --now lq-cpa.service。
- 登录后可立即对比、手动同步或设置定时拉取间隔。0 表示关闭定时拉取。

## 测试

运行 python3 -m unittest -v test_syncer。测试使用模拟接口和临时状态文件。
