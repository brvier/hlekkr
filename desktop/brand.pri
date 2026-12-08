# The project's name is written in core/brand only: the binary's name and
# the texts that show it are read from there, with qmake's own functions so
# that no shell tool is needed.
BRAND_LINES = $$cat($$PWD/../core/brand/brand.go, lines)
BRAND_NAME = $$find(BRAND_LINES, "^const Name = ")
BRAND_NAME = $$replace(BRAND_NAME, "^const Name = \"(.*)\"$", "\\1")
BRAND_DISPLAY = $$find(BRAND_LINES, "^const DisplayName = ")
BRAND_DISPLAY = $$replace(BRAND_DISPLAY, "^const DisplayName = \"(.*)\"$", "\\1")
isEmpty(BRAND_NAME)|isEmpty(BRAND_DISPLAY): error("core/brand/brand.go: Name or DisplayName not found")

# qmake APP_VERSION=X.Y.Z sets the version shown by --version.
isEmpty(APP_VERSION): APP_VERSION = dev

DEFINES += BRAND_NAME=\\\"$$BRAND_NAME\\\" BRAND_DISPLAY=\\\"$$BRAND_DISPLAY\\\" APP_VERSION=\\\"$$APP_VERSION\\\"
