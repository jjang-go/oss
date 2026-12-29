package migrate

import (
	"io"

	"github.com/jjang-go/oss/pkg/ossfs"
)

// FilterOptions는 pkg/ossfs.Filter 공용 필터의 별칭이다.
type FilterOptions = ossfs.Filter

// ParseKeysReader는 pkg/ossfs.ParseKeysReader에 위임한다.
func ParseKeysReader(r io.Reader) ([]string, error) {
	return ossfs.ParseKeysReader(r)
}

// LoadKeysFile은 pkg/ossfs.LoadKeysFile에 위임한다.
func LoadKeysFile(filePath string) ([]string, error) {
	return ossfs.LoadKeysFile(filePath)
}
