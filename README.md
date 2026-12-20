# vpsetuper

Первичная настройка VPS на Debian 12/13 или Ubuntu 22.04/24.04/26.04 LTS с systemd. Поддерживаются `amd64` и `arm64`. Для установки нужны права root и сетевой доступ к APT-репозиториям, GitHub и репозиторию Docker.

## Сборка и запуск

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -o vpsetuper .
# Для ARM-сервера используйте GOARCH=arm64.
```

Перенесите бинарник на VPS и запустите его. Hostname читается из stdin.

```sh
sudo ./vpsetuper
printf '%s\n' vps-01.example.org | sudo ./vpsetuper --user deploy
```

Утилита обновляет системное имя и локальное разрешение имени. Oh My Zsh ставится для пользователя `--user`, пользователя, вызвавшего `sudo`, или для root при прямом запуске. Утилита включает стандартный экспорт `PATH` в обычном шаблоне `.zshrc` и устанавливает тему `alanpeabody`. Чтобы открыть настроенную оболочку в текущей SSH-сессии, запустите `zsh`.

Docker Engine и Compose устанавливаются из официального стабильного APT-репозитория Docker. Повторный запуск также удаляет старые пакеты Docker и устанавливает выбранные версии. На это время Docker может стать недоступен. Контейнеры, образы, тома и конфигурация сохраняются. Установленные `cron`, `make` и задания cron сохраняются. Для ручных, Snap, Docker Desktop и rootless-установок утилита сообщит, какой компонент требует отдельной миграции.

## Восстановление

При ошибке утилита выводит этап сбоя. Резервные копии изменённых файлов находятся рядом с ними и имеют суффикс `.vpsetuper-backup.*`.

При сбое во время замены Docker журнал `/var/lib/vpsetuper/docker-replacement.json` содержит исходные пакеты, целевые версии и последний этап. Скачанные пакеты находятся в `/var/cache/vpsetuper/archives`. Следуйте подсказке для обнаруженного состояния APT или systemd и повторите запуск с тем же hostname.

## Проверки

Для проверок нужны Docker и Make. Обе цели используют общий Linux-образ с Go 1.25.4 и golangci-lint v2.16.0. Docker сохраняет кеши модулей, сборки и линтера между запусками. [Выпуск golangci-lint v2.16.0](https://github.com/golangci/golangci-lint/releases/tag/v2.16.0)

```sh
make test
make lint
```

`make check` запускает тесты и линтер.

В одноразовой VM с systemd выполните от root `sh tests/vm.sh clean` для чистой установки либо `sh tests/vm.sh distro` для миграции с дистрибутивного Docker. Бинарник ожидается в `/usr/local/bin/vpsetuper`. Путь можно указать через `VPSETUPER_BINARY`. После перезагрузки выполните `sh tests/vm.sh after-reboot`. Для проверки cloud-init используйте образ с datasource NoCloud или образ провайдера.
