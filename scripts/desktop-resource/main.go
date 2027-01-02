// Command desktop-resource adds the Windows icon and version to a private build.
package main

import (
	"debug/buildinfo"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"

	"github.com/tc-hib/winres"
	"github.com/tc-hib/winres/version"
)

func main() {
	if len(os.Args) != 5 {
		log.Fatal("usage: desktop-resource input.exe output.exe icon.ico version")
	}
	if err := build(os.Args[1], os.Args[2], os.Args[3], os.Args[4]); err != nil {
		log.Fatal(err)
	}
}

func build(input, output, iconPath, release string) error {
	src, err := os.Open(input)
	if err != nil {
		return err
	}
	defer src.Close()
	resources, err := winres.LoadFromEXE(src)
	if err != nil && err != winres.ErrNoResources {
		return err
	}
	file, err := os.Open(iconPath)
	if err != nil {
		return err
	}
	defer file.Close()
	icon, err := winres.LoadICO(file)
	if err != nil {
		return err
	}
	// Wails loads group 3 for the taskbar. Explorer uses the first group.
	if err := resources.SetIcon(winres.ID(3), icon); err != nil {
		return err
	}
	var info version.Info
	base, _, prerelease := strings.Cut(release, "-")
	parts := strings.Split(base, ".")
	if len(parts) != 3 {
		return fmt.Errorf("invalid version %q", release)
	}
	for i, part := range parts {
		n, err := strconv.ParseUint(part, 10, 16)
		if err != nil {
			return err
		}
		info.FileVersion[i] = uint16(n)
	}
	info.ProductVersion = info.FileVersion
	info.Flags.Prerelease = prerelease
	for key, value := range map[string]string{
		version.ProductName: "QuailHarness", version.FileDescription: "QuailHarness",
		version.CompanyName: "SuperQuail", version.OriginalFilename: "QuailHarness.exe",
		version.FileVersion: release, version.ProductVersion: release,
	} {
		if err := info.Set(version.LangDefault, key, value); err != nil {
			return err
		}
	}
	resources.SetVersionInfo(info)

	// Append resources without relocating Go's symbol table. Verify that the
	// finished executable still exposes the module and source revision.
	dst, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
	if err != nil {
		return err
	}
	err = resources.WriteToEXE(dst, src)
	closeErr := dst.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	_, err = buildinfo.ReadFile(output)
	return err
}
