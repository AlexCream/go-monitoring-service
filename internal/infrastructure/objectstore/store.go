// Package objectstore guarda los archivos de log en un bucket privado de un
// almacenamiento compatible con S3 (RustFS en desarrollo y en el servidor).
package objectstore

import (
	"context"
	"fmt"
	"io"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// Config configura la conexion.
type Config struct {
	// Endpoint es HOST:PUERTO, sin esquema (por ejemplo, storage:9000).
	Endpoint  string
	AccessKey string
	SecretKey string
	UseSSL    bool
	Bucket    string
	Region    string
}

// Store implementa monitor/application.ObjectStore sobre minio-go.
type Store struct {
	client *minio.Client
	bucket string
}

// New crea el cliente. No hace peticiones: la conexion se comprueba con EnsureBucket.
func New(config Config) (*Store, error) {
	client, err := minio.New(config.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(config.AccessKey, config.SecretKey, ""),
		Secure: config.UseSSL,
		Region: config.Region,
	})
	if err != nil {
		return nil, fmt.Errorf("create object store client: %w", err)
	}

	return &Store{client: client, bucket: config.Bucket}, nil
}

// EnsureBucket crea el bucket si no existe. Queda privado: los logs solo se descargan a
// traves de la API, que exige sesion de administrador.
func (s *Store) EnsureBucket(ctx context.Context) error {
	exists, err := s.client.BucketExists(ctx, s.bucket)
	if err != nil {
		return fmt.Errorf("check bucket: %w", err)
	}

	if exists {
		return nil
	}

	if err := s.client.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{}); err != nil {
		return fmt.Errorf("create bucket: %w", err)
	}

	return nil
}

// Put sube un objeto.
func (s *Store) Put(ctx context.Context, key, contentType string, body io.Reader, size int64) error {
	_, err := s.client.PutObject(ctx, s.bucket, key, body, size, minio.PutObjectOptions{
		ContentType: contentType,
	})

	return err
}

// Open abre un objeto para leerlo; quien llama lo cierra.
func (s *Store) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	object, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, err
	}

	// GetObject no consulta el almacenamiento hasta leer: Stat detecta que no existe.
	if _, err := object.Stat(); err != nil {
		object.Close()

		return nil, err
	}

	return object, nil
}

// Delete elimina objetos; los que no existen no son un error.
func (s *Store) Delete(ctx context.Context, keys ...string) error {
	var firstErr error

	for _, key := range keys {
		if err := s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	return firstErr
}
